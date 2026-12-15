/*
 * Copyright (c) 2022 NetLOX Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at:
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package loadbalancer

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/loxilb-io/kube-loxilb/pkg/api"
)

// A peer holds one rule for a key: the address, port and protocol, and on the
// gateway the host, path and model as well. Two Services name the same key
// for a moment when a listener's port moves between the Gateway's ingress
// service and a pool without inference settings: an L4 rule and a fullproxy
// rule, neither with a host or a path. Sent while the other was there, the
// second rule was refused with the 409 that reads as success, the read-back
// found nothing under its id and deleted the rule under its key - the other
// Service's - to add its own, and the other Service's delete, naming the same
// key, then took that one. The port was left without a rule until the next
// periodic check; on plain loxilb, which is not read back or checked, for
// good.
//
// So a rule is not sent to a peer while another Service's rule holds its key
// there (ruleHolders), and a delete does not name a key another Service's
// rule holds. Nor is an L4 rule sent to a gateway while a pool's rule is on
// its address and port (heldRule). The peer stays pending for the rule, which
// the Service's retries send (retryPeers), and the Service is queued as soon
// as the holder has had its sync - the one that takes its rule off - rather
// than after its backoff (listener_wait.go).

// ruleKey - what a peer keys a rule by.
type ruleKey struct {
	ip    string
	port  uint16
	proto string
	// The gateway alone tells rules on one address and port apart by these.
	host, path, match, model string
}

// keyAsNamed - the key svc names on peer c as it stands, which a delete of it
// asks for.
func keyAsNamed(c *api.LoxiClient, svc *api.LoadBalancerService) ruleKey {
	key := ruleKey{ip: svc.ExternalIP, port: svc.Port, proto: strings.ToLower(svc.Protocol)}
	if c.IsInferenceGateway() {
		key.host, key.path, key.model = strings.ToLower(svc.Host), svc.PathPrefix, svc.ModelName
		key.match = string(svc.PathMatchMode)
	}
	return key
}

// keyOn - the key peer c holds svc's rule under: for an inference rule the
// one that peer serves it by (keyInferenceRule), whatever host the rule
// carries here.
func (m *Manager) keyOn(c *api.LoxiClient, svc *api.LoadBalancerService) ruleKey {
	key := keyAsNamed(c, svc)
	if c.IsInferenceGateway() && m.hasTwoKeys(svc) {
		key.host = ""
		if !hostlessRuleSupported(c) {
			key.host = strings.ToLower(svc.ExternalIP)
		}
	}
	return key
}

// ruleOwner - the Service a rule is named for: the name without its instance.
func ruleOwner(name string) string {
	if i := strings.LastIndex(name, ":"); i >= 0 {
		return name[:i]
	}
	return name
}

// ruleHolders - the other Services, by cache key, whose rule holds key on
// peer c, for a rule named name: installed there, or not known not to be.
func (m *Manager) ruleHolders(c *api.LoxiClient, name string, key ruleKey) []string {
	return m.rulesBeside(c, name, key, func(other *api.LoadBalancerService) bool {
		return m.keyOn(c, other) == key
	})
}

// poolRulesBeside - the other Services, by cache key, with a pool's rule on
// peer c on the address, port and protocol of key: a fullproxy rule that is
// not a gateway route's.
func (m *Manager) poolRulesBeside(c *api.LoxiClient, name string, key ruleKey) []string {
	return m.rulesBeside(c, name, key, func(other *api.LoadBalancerService) bool {
		return other.Mode == api.LBModeFullProxy && !other.GatewayRoute
	})
}

// rulesBeside - the other Services, by cache key, with a rule that holds picks
// on peer c on the address, port and protocol of key, for a rule named name:
// installed there, or not known not to be.
func (m *Manager) rulesBeside(c *api.LoxiClient, name string, key ruleKey, holds func(*api.LoadBalancerService) bool) []string {
	var holders []string
	for cacheKey, entry := range m.lbCache {
		held := false
		for _, sp := range entry.LbServicePairs {
			if sp.ExternalIP != key.ip || sp.Port != key.port || !strings.EqualFold(sp.Protocol, key.proto) {
				continue
			}
			if st, known := sp.peers[c.Host]; known && st.phase != peerInstalled {
				continue
			}
			for i := range sp.LbModelList {
				other := &sp.LbModelList[i].Service
				if ruleOwner(other.Name) != ruleOwner(name) && holds(other) {
					held = true
				}
			}
		}
		if held {
			holders = append(holders, cacheKey)
		}
	}
	sort.Strings(holders)
	return holders
}

// ruleHeldError - a rule was not sent to a peer: other Services' rules hold
// its place there.
type ruleHeldError struct {
	peer    string
	place   string
	holders []string
	// how - in what way the holders' rules hold the place.
	how string
}

func (e *ruleHeldError) Error() string {
	return fmt.Sprintf("loxilb-lb(%s): the rule of %s holds %s %s; sent once that rule is gone",
		e.peer, strings.Join(e.holders, ", "), e.place, e.how)
}

// heldRule - the error for svc's rule not sent to peer c, or nil when no
// other Service's rule holds its place there. svc is the rule as c is sent it.
//
// Its place is its key, and for an L4 rule on a gateway the whole address and
// port while a pool's rule is on them. The two have different keys there, and
// the gateway serves the L4 rule ahead of the pool's, so both can be on it.
// But a gateway before v0.9.9.2 that deletes a fullproxy rule deletes the
// data path of the L4 rule on its address and port with it, and goes on
// listing the L4 rule: a port given back by a pool - the L4 rule sent, then
// the pool's deleted - answered nothing from then on, and nothing here saw a
// rule missing. A gateway route's rule is not waited for: a port that goes
// back from a Gateway's direct routes keeps their rules until the L4 rule is
// on every peer (released_ports.go), so that wait would not end.
func (m *Manager) heldRule(c *api.LoxiClient, svc *api.LoadBalancerService) error {
	if m.appendsEndpoints() {
		// The rule is shared, with other clusters and so with other Services.
		return nil
	}
	key := keyAsNamed(c, svc)
	holders, how := m.ruleHolders(c, svc.Name, key), "under the same key"
	if len(holders) == 0 && c.IsInferenceGateway() && svc.Mode != api.LBModeFullProxy {
		holders, how = m.poolRulesBeside(c, svc.Name, key), "as a pool's, which an L4 rule is not put beside"
	}
	if len(holders) == 0 {
		return nil
	}
	return &ruleHeldError{peer: c.Host, holders: holders, how: how,
		place: fmt.Sprintf("%s:%d/%s", svc.ExternalIP, svc.Port, strings.ToLower(svc.Protocol))}
}

// isRuleHeld - whether err says a rule was not sent because its key is held.
func isRuleHeld(err error) bool {
	var held *ruleHeldError
	return errors.As(err, &held)
}

// holdersOf - the Services the rules that errs say were not sent wait for.
func holdersOf(errs ...error) []string {
	seen := map[string]bool{}
	var holders []string
	for _, err := range errs {
		var held *ruleHeldError
		if !errors.As(err, &held) {
			continue
		}
		for _, key := range held.holders {
			if !seen[key] {
				seen[key] = true
				holders = append(holders, key)
			}
		}
	}
	sort.Strings(holders)
	return holders
}

// waitForHolders - a Service's rule waits for the rules of holders to go: it
// is queued when each of them has had its sync (wakeListenerWaiters).
func (m *Manager) waitForHolders(cacheKey string, holders []string) {
	if len(holders) == 0 {
		return
	}
	wait := m.listenerWaits[cacheKey]
	if wait == nil {
		wait = listenerWait{}
	}
	for _, key := range holders {
		if _, ok := wait[key]; !ok {
			wait[key] = false
		}
	}
	m.keepListenerWait(cacheKey, wait)
}
