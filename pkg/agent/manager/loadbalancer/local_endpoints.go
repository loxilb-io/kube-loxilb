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
	"errors"
	"sort"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	"github.com/loxilb-io/kube-loxilb/pkg/k8s"
)

// A Service with externalTrafficPolicy Local is sent to the nodes that hold
// its endpoints: kube-proxy answers its node port on those alone. For a
// Service with a selector they are the nodes of the pods it selects
// (k8s.GetServiceLocalEndpoints).
//
// A Service without a selector has its endpoints written for it, as a
// Gateway's ingress service has by the Gateway manager. Listed by its
// selector, it had every pod of its namespace, an empty selector matching
// them all, and so the node of each for an endpoint: the ones that hold none
// of its endpoints too, where its node port answers nothing. Its nodes are
// read from its EndpointSlices instead, as kube-proxy reads them.

// localEndpointsFromSlices - whether svc is sent to the nodes its
// EndpointSlices name.
func localEndpointsFromSlices(svc *corev1.Service) bool {
	return svc.Spec.Type == corev1.ServiceTypeLoadBalancer &&
		svc.Spec.ExternalTrafficPolicy == corev1.ServiceExternalTrafficPolicyTypeLocal &&
		len(svc.Spec.Selector) == 0
}

// sliceLocalEndpoints - the addresses of the nodes that hold a ready endpoint
// of svc, by its EndpointSlices of the endpoints' address family. An endpoint
// that names no node is on none, as it is for kube-proxy.
func (m *Manager) sliceLocalEndpoints(svc *corev1.Service, addrType string, nodeMatchList []string) ([]string, error) {
	if m.endpointSliceLister == nil {
		return nil, errors.New("EndpointSlices are not watched")
	}
	slices, err := m.endpointSliceLister.EndpointSlices(svc.Namespace).List(
		labels.SelectorFromSet(labels.Set{discoveryv1.LabelServiceName: svc.Name}))
	if err != nil {
		return nil, err
	}

	family := discoveryv1.AddressTypeIPv4
	if addrType == "ipv6" {
		family = discoveryv1.AddressTypeIPv6
	}
	holds := map[string]bool{}
	for _, slice := range slices {
		if slice.AddressType != family {
			continue
		}
		for _, ep := range slice.Endpoints {
			if ep.NodeName == nil || *ep.NodeName == "" {
				continue
			}
			// Ready unset is ready.
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
				continue
			}
			holds[*ep.NodeName] = true
		}
	}
	names := make([]string, 0, len(holds))
	for name := range holds {
		names = append(names, name)
	}
	sort.Strings(names)

	var endpoints []string
	seen := map[string]bool{}
	for _, name := range names {
		node, err := m.nodeLister.Get(name)
		if err != nil {
			klog.V(4).Infof("service %s/%s: node %s of an endpoint: %v", svc.Namespace, svc.Name, name, err)
			continue
		}
		addr, err := m.getNodeAddress(*node, addrType)
		if err != nil {
			klog.V(4).Infof("service %s/%s: node %s of an endpoint: %v", svc.Namespace, svc.Name, name, err)
			continue
		}
		if len(nodeMatchList) > 0 && !k8s.MatchNodeinNodeList(addr, nodeMatchList) {
			continue
		}
		if !seen[addr] {
			seen[addr] = true
			endpoints = append(endpoints, addr)
		}
	}
	if len(endpoints) == 0 {
		return nil, errors.New("no active endpoints")
	}
	return endpoints, nil
}

// watchLocalEndpointSlices - have a change to the EndpointSlices of a Service
// that is sent to the nodes they name queue it. Nothing of the Service
// changes when its endpoints move to another node, and until the next resync
// it would be sent to the node they left.
func (m *Manager) watchLocalEndpointSlices(endpointSlices cache.SharedIndexInformer) {
	_, err := endpointSlices.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    m.enqueueLocalServiceOfSlice,
		UpdateFunc: func(old, cur interface{}) { m.enqueueLocalServiceOfSlice(cur) },
		DeleteFunc: m.enqueueLocalServiceOfSlice,
	})
	if err != nil {
		klog.Errorf("unable to watch EndpointSlices; a Service sent to the nodes they name follows the resync only: %v", err)
	}
}

// enqueueLocalServiceOfSlice - queue the Service an EndpointSlice belongs to,
// when it is sent to the nodes its slices name.
func (m *Manager) enqueueLocalServiceOfSlice(obj interface{}) {
	if deletedState, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = deletedState.Obj
	}
	eps, ok := obj.(*discoveryv1.EndpointSlice)
	if !ok || m.serviceLister == nil {
		return
	}
	name := eps.Labels[discoveryv1.LabelServiceName]
	if name == "" {
		return
	}
	svc, err := m.serviceLister.Services(eps.Namespace).Get(name)
	if err != nil {
		return
	}
	if localEndpointsFromSlices(svc) {
		m.enqueueService(svc)
	}
}
