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
	"fmt"
	"strings"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"

	"github.com/loxilb-io/kube-loxilb/pkg/api"
)

// ErrListenerSettingConflict - the Service shares a listener with an older one
// that declares another connection limit or timeout, and is not served there.
var ErrListenerSettingConflict = errors.New("an older Service on the same listener declares another connection limit or timeout")

// defaultTimeoutTCPInspect - what the gateway takes a timeoutTcpInspect of 0
// for, and so compares it as.
const defaultTimeoutTCPInspect = 10000

// listenerSettings - the connection settings of a rule: its connection limit
// and its three timeouts. The gateway applies them to a listener - address,
// port and protocol - and not to a rule, so it keeps one of each for all the
// fullproxy rules there, and refuses a rule that declares another (HTTP 400).
//
// Held as the gateway compares them: by the value sent, and a
// timeoutTcpInspect of 0 as its default.
type listenerSettings struct {
	connectionLimit      uint32
	timeoutMemberConnect uint32
	timeoutMemberData    uint32
	timeoutTCPInspect    uint32
}

// listenerSettingsFrom - the connection settings among a rule's gateway
// arguments.
func listenerSettingsFrom(args api.GatewayArgs) listenerSettings {
	s := listenerSettings{
		connectionLimit:      args.ConnectionLimit,
		timeoutMemberConnect: args.TimeoutMemberConnect,
		timeoutMemberData:    args.TimeoutMemberData,
		timeoutTCPInspect:    args.TimeoutTCPInspect,
	}
	if s.timeoutTCPInspect == 0 {
		s.timeoutTCPInspect = defaultTimeoutTCPInspect
	}
	return s
}

// listenerSettingsOf - the connection settings a Service declares. ok is false
// for a Service whose gateway annotations do not parse: it is not programmed
// (InvalidGatewayArgs), so it holds no listener to a value.
func (m *Manager) listenerSettingsOf(svc *corev1.Service) (settings listenerSettings, ok bool) {
	args, _, err := m.getGatewayArgs(svc)
	if err != nil {
		return listenerSettings{}, false
	}
	return listenerSettingsFrom(args), true
}

// settingsApart - the connection annotations two Services on a listener
// declare differently, each with the value of the Service that holds the
// listener and of the one that yields: what the yielding one's event says.
func (m *Manager) settingsApart(holder, yielder *corev1.Service) string {
	written := func(svc *corev1.Service, key string) string {
		if v := svc.Annotations[key]; v != "" {
			return v
		}
		return "unset"
	}
	a, _ := m.listenerSettingsOf(holder)
	b, _ := m.listenerSettingsOf(yielder)

	var apart []string
	for _, v := range []struct {
		key  string
		same bool
	}{
		{connectionLimitAnnotation, a.connectionLimit == b.connectionLimit},
		{timeoutMemberConnectAnnotation, a.timeoutMemberConnect == b.timeoutMemberConnect},
		{timeoutMemberDataAnnotation, a.timeoutMemberData == b.timeoutMemberData},
		{timeoutTCPInspectAnnotation, a.timeoutTCPInspect == b.timeoutTCPInspect},
	} {
		if !v.same {
			apart = append(apart, fmt.Sprintf("%s (%s there, %s here)", v.key, written(holder, v.key), written(yielder, v.key)))
		}
	}
	return strings.Join(apart, ", ")
}
