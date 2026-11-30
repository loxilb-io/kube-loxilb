package gatewayapi

import (
	"fmt"
	"strings"
	"testing"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// pathRule - a route rule matching path, or every path when path is "", to
// backends. A path ending in "=" is an Exact match; one starting with "?" is
// matched on a header as well.
func pathRule(path string, backends ...v1.HTTPBackendRef) v1.HTTPRouteRule {
	rule := v1.HTTPRouteRule{BackendRefs: backends}
	if path == "" {
		return rule
	}
	match := v1.HTTPRouteMatch{}
	if strings.HasPrefix(path, "?") {
		path = strings.TrimPrefix(path, "?")
		match.Headers = []v1.HTTPHeaderMatch{{Name: "X-Canary", Value: "yes"}}
	}
	matchType := v1.PathMatchPathPrefix
	if strings.HasSuffix(path, "=") {
		matchType, path = v1.PathMatchExact, strings.TrimSuffix(path, "=")
	}
	match.Path = &v1.HTTPPathMatch{Type: &matchType, Value: &path}
	rule.Matches = []v1.HTTPRouteMatch{match}
	return rule
}

func weighted(name string, weight int32) v1.HTTPBackendRef {
	ref := backendRef("", "", name)
	ref.Weight = &weight
	return ref
}

// ingressPaths - the paths of route's Ingress on web-gw's HTTP listener, as
// path(type) -> backend, and its notes.
func ingressPaths(t *testing.T, rules ...v1.HTTPRouteRule) (map[string]string, []string) {
	t.Helper()
	route := webRoute()
	route.Spec.Rules = rules
	gw := webGateway()
	ing, unserved, notes := servingManager(nil).listenerIngress(route, gw,
		listenerAttachment{Listener: &gw.Spec.Listeners[0], Hostnames: route.Spec.Hostnames}, nil)
	if unserved != "" {
		t.Fatalf("unserved: %s", unserved)
	}
	got := map[string]string{}
	if ing == nil {
		return got, notes
	}
	for _, rule := range ing.Spec.Rules {
		for _, p := range rule.HTTP.Paths {
			key := fmt.Sprintf("%s(%s)", p.Path, *p.PathType)
			if _, twice := got[key]; twice {
				t.Errorf("path %s is on the Ingress twice", key)
			}
			got[key] = p.Backend.Service.Name
		}
	}
	return got, notes
}

func notesSay(notes []string, want string) bool {
	for _, n := range notes {
		if strings.Contains(n, want) {
			return true
		}
	}
	return false
}

// loxilb-ingress makes a gateway rule of each Ingress path, and the gateway
// keeps one for a host and path, Exact and PathPrefix alike. A route that
// asked its Ingress for one path twice was served by whichever rule
// loxilb-ingress sent last, and loxilb-ingress, finding a rule missing, made
// them all again each time it looked. The Ingress has the path once, by the
// spec's precedence, and the route's status says what was left out.
func TestARouteAsksItsIngressForAPathOnce(t *testing.T) {
	a, b := backendRef("", "", "web-a"), backendRef("", "", "web-b")
	tests := []struct {
		name  string
		rules []v1.HTTPRouteRule
		want  map[string]string
		note  string // "" for none
	}{
		{name: "an Exact and a PathPrefix match of one path",
			rules: []v1.HTTPRouteRule{pathRule("/x", b), pathRule("/x=", a)},
			want:  map[string]string{"/x(Exact)": "web-a"},
			note:  `path "/x" is served as an Exact match of rule 1, not as a PathPrefix match of rule 0`},
		{name: "two rules for one path",
			rules: []v1.HTTPRouteRule{pathRule("/x", a), pathRule("/x", b)},
			want:  map[string]string{"/x(Prefix)": "web-a"},
			note:  "not as a PathPrefix match of rule 1"},
		{name: "a trailing slash is the same path",
			rules: []v1.HTTPRouteRule{pathRule("/t/", b), pathRule("/t", a)},
			want:  map[string]string{"/t(Prefix)": "web-b"},
			note:  `path "/t" is served as a PathPrefix match of rule 0`},
		{name: "a match on a header goes after one without",
			rules: []v1.HTTPRouteRule{pathRule("?/x", b), pathRule("/x", a)},
			want:  map[string]string{"/x(Prefix)": "web-a"},
			note:  "not as a PathPrefix match on headers, query parameters or method of rule 0"},
		{name: "the same path to the same backend twice",
			rules: []v1.HTTPRouteRule{pathRule("/x", a), pathRule("/x/", a)},
			want:  map[string]string{"/x(Prefix)": "web-a"}},
		{name: "a rule without matches is PathPrefix /",
			rules: []v1.HTTPRouteRule{pathRule("", a), pathRule("/", b)},
			want:  map[string]string{"/(Prefix)": "web-a"},
			note:  "not as a PathPrefix match of rule 1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, notes := ingressPaths(t, tc.rules...)
			if !mapsEqual(got, tc.want) {
				t.Errorf("paths %v, want %v", got, tc.want)
			}
			if tc.note == "" && len(notes) > 0 {
				t.Errorf("notes %q, want none", notes)
			}
			if tc.note != "" && !notesSay(notes, tc.note) {
				t.Errorf("notes %q, want one saying %q", notes, tc.note)
			}
		})
	}
}

// An Ingress path carries one backend. A rule that splits its traffic got a
// path for each backend, which loxilb-ingress made one rule of, served by the
// backend it sent last, weight 0 included.
func TestARuleThatSplitsItsTrafficGetsOneBackend(t *testing.T) {
	tests := []struct {
		name     string
		backends []v1.HTTPBackendRef
		want     string // "" for no path
		note     string
	}{
		{name: "the same weight: the first",
			backends: []v1.HTTPBackendRef{backendRef("", "", "web-a"), backendRef("", "", "web-b")},
			want:     "web-a", note: "rule 0 splits its traffic between backends, and its Ingress carries one: all of it goes to web-a"},
		{name: "the largest weight",
			backends: []v1.HTTPBackendRef{weighted("web-a", 1), weighted("web-b", 9)},
			want:     "web-b", note: "all of it goes to web-b"},
		{name: "a backend of weight 0 gets nothing",
			backends: []v1.HTTPBackendRef{weighted("web-a", 0), weighted("web-b", 1)},
			want:     "web-b"},
		{name: "no backend with a weight",
			backends: []v1.HTTPBackendRef{weighted("web-a", 0)},
			note:     "rule 0 has no backend with a weight"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, notes := ingressPaths(t, pathRule("/", tc.backends...))
			want := map[string]string{}
			if tc.want != "" {
				want["/(Prefix)"] = tc.want
			}
			if !mapsEqual(got, want) {
				t.Errorf("paths %v, want %v", got, want)
			}
			if tc.note == "" && len(notes) > 0 {
				t.Errorf("notes %q, want none", notes)
			}
			if tc.note != "" && !notesSay(notes, tc.note) {
				t.Errorf("notes %q, want one saying %q", notes, tc.note)
			}
		})
	}
}

// A route's claim on a pair is the path its Ingress keeps: one with an Exact
// and a PathPrefix match of /x claims it as Exact, ahead of an older route's
// PathPrefix.
func TestARouteClaimsAPairAsItsIngressKeepsIt(t *testing.T) {
	old := sharingRoute("old", 0, "web-a", "/x")
	young := sharingRoute("young", 1, "web-b", "/x", "/x=")
	h := precedenceManager([]*v1.Gateway{webGateway()}, old, young)

	got, _ := servedPaths(t, h, young)
	if got["http shop.example.com|/x"] != "web-b" {
		t.Errorf("younger route serves %v, want /x on HTTP", got)
	}
	if got, _ := servedPaths(t, h, old); got["http shop.example.com|/x"] != "" {
		t.Errorf("older route serves %v, want /x left to the younger one's Exact match", got)
	}
}
