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
	"slices"
	"strings"

	netv1 "k8s.io/api/networking/v1"
	"k8s.io/klog/v2"
	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The paths of a route's Ingress.
//
// loxilb-ingress makes a gateway rule of each Ingress path, and the gateway
// keeps one rule for a host and path: a second one replaces the first, and
// an Exact and a PathPrefix match of one path share its endpoint pool. So an
// Ingress that asks for a host and path twice is served by one of them, the
// one loxilb-ingress picks. Before its build of 2026-11-30 that was the one
// it sent last, and counting fewer rules than it had asked for, it made them
// all again each time it looked. A route's Ingress has one path for each
// path of the route, then, picked here so that the route's status can say
// which, as its direct rules do (directRules), and carries one backend for
// each.

// ingressPath - an Ingress path for one match of a route rule, and where in
// the route it comes from.
type ingressPath struct {
	netv1.HTTPIngressPath
	exact bool
	// conditioned - the match is on headers, query parameters or method as
	// well, which an Ingress path does not carry.
	conditioned bool
	rule, match int
}

// precedes - whether p has its path before o: a match without conditions,
// which is served as it is written, where one with them would take the
// requests its conditions leave to another rule; then a PathPrefix match,
// whose rule serves an Exact match's path as well and leaves no request of
// the route without a backend, as the direct rules have it (pairPrecedes);
// then the rule's and the match's order.
func (p ingressPath) precedes(o ingressPath) bool {
	if p.conditioned != o.conditioned {
		return !p.conditioned
	}
	if p.exact != o.exact {
		return !p.exact
	}
	if p.rule != o.rule {
		return p.rule < o.rule
	}
	return p.match < o.match
}

// servesAs - whether p's path serves what o asks for: to the same backend,
// and every path o matches - a PathPrefix serves an Exact match's path too.
func (p ingressPath) servesAs(o ingressPath) bool {
	return *p.Backend.Service == *o.Backend.Service && (p.exact == o.exact || !p.exact)
}

func (p ingressPath) describe() string {
	kind := "a PathPrefix match"
	if p.exact {
		kind = "an Exact match"
	}
	if p.conditioned {
		kind += " on headers, query parameters or method"
	}
	return fmt.Sprintf("%s of rule %d", kind, p.rule)
}

// onePathEach - paths with one left for each path, the first by precedence,
// and notes on the others that would have been served otherwise.
func onePathEach(paths []ingressPath) ([]ingressPath, []string) {
	var order []string
	byPath := map[string][]ingressPath{}
	for _, p := range paths {
		if _, ok := byPath[p.Path]; !ok {
			order = append(order, p.Path)
		}
		byPath[p.Path] = append(byPath[p.Path], p)
	}

	var kept []ingressPath
	var notes []string
	for _, path := range order {
		group := byPath[path]
		first := 0
		for i := range group {
			if group[i].precedes(group[first]) {
				first = i
			}
		}
		kept = append(kept, group[first])
		for i, p := range group {
			if i == first || group[first].servesAs(p) {
				continue
			}
			note := fmt.Sprintf("path %q is served as %s, not as %s: the gateway keeps one rule for a host and path",
				path, group[first].describe(), p.describe())
			if !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
	}
	return kept, notes
}

// filterTypes - the types of a rule's filters and of its backendRefs', each
// once, as they come.
func filterTypes(rule v1.HTTPRouteRule) []string {
	var types []string
	add := func(filters []v1.HTTPRouteFilter) {
		for _, f := range filters {
			if t := string(f.Type); !slices.Contains(types, t) {
				types = append(types, t)
			}
		}
	}
	add(rule.Filters)
	for _, ref := range rule.BackendRefs {
		add(ref.Filters)
	}
	return types
}

// rulePaths - the Ingress paths of rule ri of a route, one for each of its
// matches, and what it leaves out.
//
// An Ingress path carries one backend, so a rule that splits its traffic
// gets the one with the largest weight, the first of them on a tie. A
// backend of weight 0 gets no requests, and is left out.
//
// An Ingress path carries no filters either: those of the rule and of its
// backendRefs are not applied, and the rule is served without them. With no
// backend at all, as a rule that only redirects has none, it is not served.
//
// A backend in another namespace than the route's is left out unless a
// ReferenceGrant there permits it. One in another namespace than ing's is
// noted on ing, where loxilb-ingress looks for it: by the Service's name. So
// an Ingress cannot have two backends of one name in different namespaces;
// backendNamespaces holds the namespace each name has on ing so far, and a
// later one in another namespace is left out.
func (h *HTTPRouteManager) rulePaths(httpRoute *v1.HTTPRoute, ri int, rule v1.HTTPRouteRule, ing *netv1.Ingress, backendNamespaces map[string]string, warn bool) ([]ingressPath, []string) {
	type candidate struct {
		ref       v1.HTTPBackendRef
		namespace string
		weight    int32
	}
	var candidates []candidate
	var left []string
	weightless := false
	for _, backref := range rule.BackendRefs {
		// An Ingress backend is always a Service. A backendRef that
		// names something else has to be skipped rather than read as
		// one, or the Ingress ends up pointing at a Service that was
		// never created and the route silently forwards nowhere.
		switch classifyBackendRef(backref.BackendObjectReference) {
		case backendService:
		case backendInferencePool:
			// Handled by the InferencePool controller, which programs
			// the loxilb rule directly instead of going through an
			// Ingress.
			klog.V(4).Infof("HTTPRoute %s/%s: backendRef %s is an InferencePool, not an Ingress backend",
				httpRoute.Namespace, httpRoute.Name, backendRefDescription(backref.BackendObjectReference))
			continue
		default:
			if warn {
				klog.Warningf("HTTPRoute %s/%s: backendRef %s is not supported - skipping",
					httpRoute.Namespace, httpRoute.Name, backendRefDescription(backref.BackendObjectReference))
			}
			continue
		}

		weight := int32(1)
		if backref.Weight != nil {
			weight = *backref.Weight
		}
		if weight <= 0 {
			weightless = true
			continue
		}

		namespace := httpRoute.Namespace
		if backref.Namespace != nil {
			namespace = string(*backref.Namespace)
		}
		if namespace != httpRoute.Namespace && !h.referenceGrants.Permits(
			grantReference{Group: v1.GroupName, Kind: kindHTTPRoute, Namespace: httpRoute.Namespace},
			grantReference{Group: "", Kind: "Service", Namespace: namespace, Name: string(backref.Name)},
		) {
			if warn {
				klog.Warningf("HTTPRoute %s/%s: no ReferenceGrant in namespace %s permits backendRef %s - skipping",
					httpRoute.Namespace, httpRoute.Name, namespace, backendRefDescription(backref.BackendObjectReference))
			}
			continue
		}
		name := string(backref.Name)
		if had, ok := backendNamespaces[name]; ok && had != namespace {
			note := fmt.Sprintf("backendRef %s/%s is left out: its Ingress names a backend's namespace by the Service's name, and has %s/%s",
				namespace, name, had, name)
			if !slices.Contains(left, note) {
				left = append(left, note)
			}
			continue
		}
		candidates = append(candidates, candidate{ref: backref, namespace: namespace, weight: weight})
	}

	filters := filterTypes(rule)
	if len(candidates) == 0 {
		if weightless {
			left = append(left, fmt.Sprintf("rule %d has no backend with a weight", ri))
		}
		if len(rule.BackendRefs) == 0 && len(filters) > 0 {
			left = append(left, fmt.Sprintf("rule %d has filters (%s), which its Ingress does not carry, and no backend: it is not served",
				ri, strings.Join(filters, ", ")))
		}
		return nil, left
	}
	if len(filters) > 0 {
		left = append(left, fmt.Sprintf("rule %d has filters (%s), which its Ingress does not carry: they are not applied",
			ri, strings.Join(filters, ", ")))
	}
	chosen := candidates[0]
	for _, c := range candidates[1:] {
		if c.weight > chosen.weight {
			chosen = c
		}
	}
	if len(candidates) > 1 {
		left = append(left, fmt.Sprintf("rule %d splits its traffic between backends, and its Ingress carries one: all of it goes to %s",
			ri, chosen.ref.Name))
	}

	name := string(chosen.ref.Name)
	backendNamespaces[name] = chosen.namespace
	if chosen.namespace != ing.Namespace {
		ing.Annotations["external-backend-service"] = "true"
		ing.Annotations["service-"+name+"-namespace"] = chosen.namespace
	}
	var port netv1.ServiceBackendPort
	if chosen.ref.Port != nil {
		port.Number = int32(*chosen.ref.Port)
	}

	// A rule without matches matches every path, as PathPrefix /.
	matches := rule.Matches
	if len(matches) == 0 {
		matches = []v1.HTTPRouteMatch{{}}
	}
	var paths []ingressPath
	for mi, match := range matches {
		p := ingressPath{
			rule: ri, match: mi,
			conditioned: len(match.Headers) > 0 || len(match.QueryParams) > 0 || match.Method != nil,
		}
		value, pathType := "/", netv1.PathTypePrefix
		if match.Path != nil {
			if match.Path.Value != nil {
				value = *match.Path.Value
			}
			// TODO: a RegularExpression path is served as a prefix of its
			// text.
			if match.Path.Type != nil && *match.Path.Type == v1.PathMatchExact {
				pathType, p.exact = netv1.PathTypeExact, true
			}
		}
		// As Gateway API matches it: a PathPrefix /api/ matches /api and
		// /api/x, where a gateway rule with the slash takes /api/ alone.
		p.Path = normalizePath(value)
		p.PathType = &pathType
		p.Backend = netv1.IngressBackend{Service: &netv1.IngressServiceBackend{Name: name, Port: port}}
		paths = append(paths, p)
	}
	return paths, left
}
