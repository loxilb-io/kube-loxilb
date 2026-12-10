/*
 * Copyright (c) 2026 NetLOX Inc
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
	"fmt"

	"github.com/loxilb-io/kube-loxilb/pkg/api"
)

// Inference rules and their host.
//
// An inference rule - the rule of a Service with inference settings, an
// InferencePool's among them - is keyed on the gateway by a path and no host
// (inferenceRoutingKey), so that it takes a request whatever Host it carries.
// It used to be keyed by its external IP as well, which refused every request
// that reached the listener by a name, through NAT or behind another proxy.
//
// The gateway keys a rule by its host, so the two are different rules there,
// and a peer can be left holding the one it should not have:
//
//   - after kube-loxilb is upgraded, the rule under the external IP. The
//     gateway finds it before the rule without a host for a request to that
//     address, and nothing updates its endpoints any more.
//   - a gateway that does not find a rule without a host for every request
//     (hostlessRuleSupported) still gets the rule under the external IP - and
//     holds the other one once it is replaced by such a build.
//
// So a peer is given the rule under the key it serves (keyInferenceRule) and
// then cleared of the same rule under the other key, in that order: until the
// second step both rules are there with the same endpoints, and no request is
// left without one. Which key a gateway holds the rule under is not kept - its
// build may have changed since, and an install may have failed between the
// two steps - so a delete names both (rulesToDelete).
//
// With appended endpoints (AppendEPs) none of this applies. The rule is shared
// with other clusters, which hold it under the external IP, and removing a
// key would take their endpoints with it: the rule keeps the external IP as
// its host (makeLoxiLoadBalancerModel), and that is its one key.

// isInferenceRule - whether svc is a rule inferenceRoutingKey keys: one with
// inference settings that is not a gateway route, whose key is its route's.
func isInferenceRule(svc *api.LoadBalancerService) bool {
	return !svc.GatewayRoute && (svc.AIArgs.IsSet() || svc.Sel.IsInferenceGatewayOnly())
}

// hostlessRuleSupported - whether peer c finds a rule without a host for a
// request whatever its Host.
//
// No version feature says that by itself. FeatureWildcardHost stands in for
// it: the lookup it names is the exact host, then a wildcard, then a rule
// without a host, so a build that lists it has that last step. The step is
// older than the feature (loxilb-ebpf 18900b23, 2026-08-25); a gateway from
// before it keeps a rule without a host and matches no request against it,
// which is why the rule was given a host at all. A build with the step and
// without the feature is served the old way, by its external IP.
func hostlessRuleSupported(c *api.LoxiClient) bool {
	return c.IsInferenceGateway() && c.SupportsFeature(api.FeatureWildcardHost)
}

// appendsEndpoints - whether rules are shared with other clusters, each
// adding its endpoints to them.
func (m *Manager) appendsEndpoints() bool {
	return m.networkConfig != nil && m.networkConfig.AppendEPs
}

// hasTwoKeys - whether svc is an inference rule a peer may hold under either
// of its keys.
func (m *Manager) hasTwoKeys(svc *api.LoadBalancerService) bool {
	return isInferenceRule(svc) && !m.appendsEndpoints()
}

// keyInferenceRule - give model, an inference rule, the key peer c serves it
// under, and return the same rule under the other key, which the peer must
// not be left with.
func keyInferenceRule(c *api.LoxiClient, model *api.LoadBalancerModel) *api.LoadBalancerModel {
	other := &api.LoadBalancerModel{Service: model.Service}
	if hostlessRuleSupported(c) {
		model.Service.Host, other.Service.Host = "", model.Service.ExternalIP
	} else {
		model.Service.Host, other.Service.Host = model.Service.ExternalIP, ""
	}
	return other
}

// removeOtherKey - delete from peer c an inference rule under the key the
// peer was not given it by. No such rule is the usual answer, and what is
// asked for.
func removeOtherKey(c *api.LoxiClient, other *api.LoadBalancerModel) error {
	if err := deleteRule(c, other); err != nil {
		return fmt.Errorf("loxilb-lb(%s): unable to remove the rule on %s:%d/%s under its other key (host %q): %w",
			c.Host, other.Service.ExternalIP, other.Service.Port, other.Service.Protocol, other.Service.Host, err)
	}
	return nil
}

// rulesToDelete - what a delete of lb names on peer c: lb, or for an inference
// rule on a gateway the rule under each of its keys.
//
// Any other peer is named the rule under its external IP alone, as before the
// rule lost its host. It holds neither: installLB refuses it an inference
// rule. And plain loxilb reads a delete without a host as one of whatever
// rule has the address and port, the path left aside - which may be another
// Service's, such as the Gateway's own on a listener a pool has given back.
func (m *Manager) rulesToDelete(c *api.LoxiClient, lb api.LoadBalancerModel) []api.LoadBalancerModel {
	if !m.hasTwoKeys(&lb.Service) {
		return []api.LoadBalancerModel{lb}
	}
	hostless, underExternalIP := lb, lb
	hostless.Service.Host, underExternalIP.Service.Host = "", lb.Service.ExternalIP
	if !c.IsInferenceGateway() {
		return []api.LoadBalancerModel{underExternalIP}
	}
	return []api.LoadBalancerModel{hostless, underExternalIP}
}
