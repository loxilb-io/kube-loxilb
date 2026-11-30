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

package gatewayapi

import (
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// ingressPair - a host and path loxilb-ingress keeps one rule for.
//
// loxilb-ingress serves every loxilb Ingress on one HTTP port, and on one
// HTTPS port for a host the Ingress has TLS for, whichever Gateway and
// listener it came from; the gateway under it keeps one endpoint pool for a
// host and path, Exact and Prefix alike. Two Ingresses asking for a pair take
// it from each other each time loxilb-ingress handles one of them, and the
// pair is left without a rule for up to 30 seconds when the one that has it
// goes. So the routes asking for a pair are weighed here, by their age as the
// direct rules weigh them (pairPrecedes), and only the first one's Ingress
// asks for it.
type ingressPair struct {
	https bool
	host  string
	path  string
}

// pairClaim - a route whose Ingress asks for a pair.
type pairClaim struct {
	route   types.NamespacedName
	gateway types.NamespacedName
	created metav1.Time
}

// precedes - whether c goes before o for a pair: the oldest route, then
// namespace and name, whether its Ingress asks for the path as Exact or as
// Prefix (pairPrecedes).
func (c pairClaim) precedes(o pairClaim) bool {
	if !c.created.Equal(&o.created) {
		return c.created.Before(&o.created)
	}
	return c.route.String() < o.route.String()
}

// pairOwners - for each pair the routes' Ingresses ask for, the claim that has
// it. A nil one weighs nothing: every route keeps what it asks for.
type pairOwners map[ingressPair]pairClaim

// takenBy - the claim that has pair, when it is another route's than route.
func (o pairOwners) takenBy(pair ingressPair, route types.NamespacedName) (pairClaim, bool) {
	owner, ok := o[pair]
	if !ok || owner.route == route {
		return pairClaim{}, false
	}
	return owner, true
}

// takenNote - why a path of a route's Ingress on gw is left out.
func takenNote(host, path string, owner pairClaim, gw *v1.Gateway) string {
	note := fmt.Sprintf("host %q and path %q are served for route %s", host, normalizePath(path), owner.route)
	if owner.gateway != (types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}) {
		note += fmt.Sprintf(" of gateway %s, as loxilb-ingress serves the Ingresses of every Gateway on one port", owner.gateway)
	}
	return note
}

// gatewayPort - a Gateway's port.
type gatewayPort struct {
	gateway types.NamespacedName
	port    v1.PortNumber
}

// claimedPair - a pair one of a route's Ingresses asks for.
type claimedPair struct {
	pair  ingressPair
	claim pairClaim
}

// ingressClaims - the pairs the route's Ingresses ask for, before routes are
// weighed against each other: those of the listeners it attaches to that an
// Ingress serves. assume, when set, is a port taken to be on its Gateway's
// ingress service already.
func (h *HTTPRouteManager) ingressClaims(httpRoute *v1.HTTPRoute, assume *gatewayPort) []claimedPair {
	name := types.NamespacedName{Namespace: httpRoute.Namespace, Name: httpRoute.Name}
	attaching := attachingRoute{Kind: kindHTTPRoute, Namespace: httpRoute.Namespace, Hostnames: httpRoute.Spec.Hostnames}
	nsLabels := h.namespaceLabels()

	var claims []claimedPair
	for _, parentRef := range httpRoute.Spec.ParentRefs {
		namespace, gwName, ok := gatewayOf(httpRoute.Namespace, parentRef)
		if !ok {
			continue
		}
		gw, err := h.gatewayLister.Gateways(namespace).Get(gwName)
		if err != nil || !h.servesGateway(gw) {
			continue
		}
		gateway := types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}
		ingressPorts := h.ingressPortsOf(gw)
		for _, la := range attachRoute(gw, parentRef, attaching, nsLabels).Listeners {
			onIngress := ingressPorts == nil || ingressPorts[la.Listener.Port] ||
				(assume != nil && assume.gateway == gateway && assume.port == la.Listener.Port)
			if !onIngress {
				continue
			}
			ing, _, _ := h.ingressFor(httpRoute, gw, la, nil, false)
			if ing == nil {
				continue
			}
			https := la.Listener.Protocol == v1.HTTPSProtocolType
			for _, rule := range ing.Spec.Rules {
				if rule.HTTP == nil {
					continue
				}
				for _, p := range rule.HTTP.Paths {
					claims = append(claims, claimedPair{
						pair:  ingressPair{https: https, host: rule.Host, path: normalizePath(p.Path)},
						claim: pairClaim{route: name, gateway: gateway, created: httpRoute.CreationTimestamp},
					})
				}
			}
		}
	}
	return claims
}

// ingressPairOwners - who has each pair the routes' Ingresses ask for. assume
// is as ingressClaims'. A failure to list the routes weighs nothing, as before
// routes were weighed.
func (h *HTTPRouteManager) ingressPairOwners(assume *gatewayPort) pairOwners {
	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("unable to list HTTPRoutes: %v", err)
		return nil
	}
	owners := pairOwners{}
	for _, route := range routes {
		for _, c := range h.ingressClaims(route, assume) {
			if have, ok := owners[c.pair]; !ok || c.claim.precedes(have) {
				owners[c.pair] = c.claim
			}
		}
	}
	return owners
}

// directPair - a host and path the direct rules of a Gateway's port keep one
// rule for.
type directPair struct {
	gateway types.NamespacedName
	port    v1.PortNumber
	host    string
	path    string
}

// directClaims - the pairs the route asks the direct rules of its Gateways'
// ports for: each host it has on a listener whose port the ingress service
// does not carry, with each path its rules match. Whether a rule can be held
// directly is not looked at. This is for queueing the routes a change may
// move a pair between (enqueueCompetitors), where a pair too many is a route
// read again for nothing; who has a pair is directRules' to say.
func (h *HTTPRouteManager) directClaims(httpRoute *v1.HTTPRoute) []directPair {
	var paths []string
	for _, rule := range httpRoute.Spec.Rules {
		// A rule without matches matches every path, as PathPrefix /.
		if len(rule.Matches) == 0 {
			paths = append(paths, "/")
		}
		for _, match := range rule.Matches {
			path := "/"
			if match.Path != nil && match.Path.Value != nil {
				path = *match.Path.Value
			}
			paths = append(paths, normalizePath(path))
		}
	}

	attaching := attachingRoute{Kind: kindHTTPRoute, Namespace: httpRoute.Namespace, Hostnames: httpRoute.Spec.Hostnames}
	nsLabels := h.namespaceLabels()
	var claims []directPair
	for _, parentRef := range httpRoute.Spec.ParentRefs {
		namespace, gwName, ok := gatewayOf(httpRoute.Namespace, parentRef)
		if !ok {
			continue
		}
		gw, err := h.gatewayLister.Gateways(namespace).Get(gwName)
		if err != nil || !h.servesGateway(gw) {
			continue
		}
		ingressPorts := h.ingressPortsOf(gw)
		if ingressPorts == nil {
			continue
		}
		gateway := types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}
		for _, la := range attachRoute(gw, parentRef, attaching, nsLabels).Listeners {
			if ingressPorts[la.Listener.Port] {
				continue
			}
			hosts, ok := servedHostnames(gw, la.Listener, la.Hostnames)
			if !ok {
				continue
			}
			if hosts == nil {
				hosts = []v1.Hostname{""}
			}
			for _, host := range hosts {
				for _, path := range paths {
					claims = append(claims, directPair{gateway: gateway, port: la.Listener.Port, host: strings.ToLower(string(host)), path: path})
				}
			}
		}
	}
	return claims
}

// enqueueCompetitors - queue the other routes that ask for a pair one of
// routes asks for, of an Ingress or of the direct rules: a route that comes
// may take a pair from them, and one that changes or goes may leave them one.
// Each says in its status which pairs another route has, so it is read again
// also where the rules are not its manager's to write. routes are the old and
// new objects of an event, which need not be in the lister any more.
//
// A Gateway that changes queues its own routes; one on another Gateway that
// asks for a pair its routes have waits for its own next event.
func (h *HTTPRouteManager) enqueueCompetitors(routes ...*v1.HTTPRoute) {
	pairs := map[ingressPair]bool{}
	direct := map[directPair]bool{}
	self := map[types.NamespacedName]bool{}
	for _, route := range routes {
		if route == nil {
			continue
		}
		self[types.NamespacedName{Namespace: route.Namespace, Name: route.Name}] = true
		for _, c := range h.ingressClaims(route, nil) {
			pairs[c.pair] = true
		}
		for _, p := range h.directClaims(route) {
			direct[p] = true
		}
	}
	if len(pairs) == 0 && len(direct) == 0 {
		return
	}

	others, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("unable to list HTTPRoutes: %v", err)
		return
	}
	for _, other := range others {
		if self[types.NamespacedName{Namespace: other.Namespace, Name: other.Name}] {
			continue
		}
		if h.asksForOneOf(other, pairs, direct) {
			h.queue.Add(HTTPRouteQueueEntry{other.Namespace, other.Name})
		}
	}
}

// asksForOneOf - whether route asks for one of the pairs.
func (h *HTTPRouteManager) asksForOneOf(route *v1.HTTPRoute, pairs map[ingressPair]bool, direct map[directPair]bool) bool {
	if len(pairs) > 0 {
		for _, c := range h.ingressClaims(route, nil) {
			if pairs[c.pair] {
				return true
			}
		}
	}
	if len(direct) > 0 {
		for _, p := range h.directClaims(route) {
			if direct[p] {
				return true
			}
		}
	}
	return false
}
