package gatewayapi

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1lister "k8s.io/client-go/listers/core/v1"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
	sigsv1lister "sigs.k8s.io/gateway-api/pkg/client/listers/apis/v1"
)

// sharedGateway - a Gateway in namespace infra, whose listeners all take
// routes as allowed says; nil is the API's default, its own namespace only.
func sharedGateway(allowed *v1.AllowedRoutes, listeners ...v1.Listener) *v1.Gateway {
	gw := &v1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Namespace: "infra", Name: "gw", Generation: 1},
		Spec: v1.GatewaySpec{
			GatewayClassName: testClass,
			Addresses:        []v1.GatewaySpecAddress{{Value: "10.0.0.10"}},
			Listeners:        listeners,
		},
	}
	for i := range gw.Spec.Listeners {
		gw.Spec.Listeners[i].AllowedRoutes = allowed
	}
	return gw
}

// sharedRef - a parentRef to sharedGateway's listener named section.
func sharedRef(section string) v1.ParentReference {
	namespace := v1.Namespace("infra")
	name := v1.SectionName(section)
	return v1.ParentReference{Name: "gw", Namespace: &namespace, SectionName: &name}
}

// claimingManager - a Gateway manager that sees routes, with the inference
// extension on or off.
func claimingManager(servesPools bool, routes ...*v1.HTTPRoute) *GatewayManager {
	objs := make([]interface{}, 0, len(routes))
	for _, route := range routes {
		objs = append(objs, route)
	}
	return &GatewayManager{
		httpRouteLister:      sigsv1lister.NewHTTPRouteLister(newIndexer(objs...)),
		servesInferencePools: servesPools,
		namespaceLister: corev1lister.NewNamespaceLister(newIndexer(
			namespace("infra", nil),
			namespace("apps", map[string]string{"team": "apps"}),
			namespace("other", nil),
		)),
	}
}

// ingressPortsWith - the ports gw's ingress service keeps with the routes gm
// sees.
func ingressPortsWith(gm *GatewayManager, gw *v1.Gateway) string {
	return fmt.Sprint(portsOf(ingressServicePorts(gw, gm.listenersClaimedByInferencePools(gw), nil)))
}

// A pool is served on a listener its route attaches to, and only such a
// route takes the listener from the ingress service. One from a namespace the
// listener does not take gave the pool no Service and still took the port,
// which nothing then served.
func TestARouteTheListenerRefusesClaimsNoListener(t *testing.T) {
	gw := sharedGateway(nil, listener("web", v1.HTTPProtocolType, 80, ""))

	gm := claimingManager(true, poolRoute("apps", "llm", "pool", sharedRef("web")))
	if claimed := gm.listenersClaimedByInferencePools(gw); len(claimed) != 0 {
		t.Errorf("a route from a namespace the listener does not take claimed %v", claimed)
	}
	if got, want := ingressPortsWith(gm, gw), "[http-80:80->80/TCP]"; got != want {
		t.Errorf("ingress service ports = %s, want %s", got, want)
	}

	// From the Gateway's own namespace it attaches, and takes the listener.
	gm = claimingManager(true, poolRoute("infra", "llm", "pool", sharedRef("web")))
	if claimed := gm.listenersClaimedByInferencePools(gw); !claimed["web"] {
		t.Errorf("a route the listener takes did not claim it: %v", claimed)
	}
	if got := ingressPortsWith(gm, gw); got != "[]" {
		t.Errorf("ingress service ports = %s, want none", got)
	}
}

// The same for a listener that selects its namespaces by label.
func TestAListenerThatSelectsNamespacesIsClaimedFromThoseOnly(t *testing.T) {
	selected := fromNamespaces(v1.NamespacesFromSelector, &metav1.LabelSelector{MatchLabels: map[string]string{"team": "apps"}})
	gw := sharedGateway(selected, listener("web", v1.HTTPProtocolType, 80, ""))

	gm := claimingManager(true, poolRoute("other", "llm", "pool", sharedRef("web")))
	if claimed := gm.listenersClaimedByInferencePools(gw); len(claimed) != 0 {
		t.Errorf("a route from a namespace the listener does not select claimed %v", claimed)
	}
	gm = claimingManager(true, poolRoute("apps", "llm", "pool", sharedRef("web")))
	if claimed := gm.listenersClaimedByInferencePools(gw); !claimed["web"] {
		t.Errorf("a route from a namespace the listener selects did not claim it: %v", claimed)
	}
}

// Nor does a route whose hostnames the listener does not serve.
func TestARouteWithAnotherHostnameClaimsNoListener(t *testing.T) {
	gw := sharedGateway(fromNamespaces(v1.NamespacesFromAll, nil), listener("models", v1.HTTPProtocolType, 80, "models.example.com"))

	elsewhere := poolRoute("apps", "llm", "pool", sharedRef("models"))
	elsewhere.Spec.Hostnames = hostnames("elsewhere.example.org")
	gm := claimingManager(true, elsewhere)
	if claimed := gm.listenersClaimedByInferencePools(gw); len(claimed) != 0 {
		t.Errorf("a route with none of the listener's hostnames claimed %v", claimed)
	}
	if got, want := ingressPortsWith(gm, gw), "[http-80:80->80/TCP]"; got != want {
		t.Errorf("ingress service ports = %s, want %s", got, want)
	}

	here := poolRoute("apps", "llm", "pool", sharedRef("models"))
	here.Spec.Hostnames = hostnames("models.example.com")
	gm = claimingManager(true, here)
	if claimed := gm.listenersClaimedByInferencePools(gw); !claimed["models"] {
		t.Errorf("a route with the listener's hostname did not claim it: %v", claimed)
	}
}

// Without the inference extension nothing serves a pool, so a route naming
// one takes no listener either.
func TestNoListenerIsClaimedWithoutTheInferenceExtension(t *testing.T) {
	gw := sharedGateway(fromNamespaces(v1.NamespacesFromAll, nil), listener("web", v1.HTTPProtocolType, 80, ""))
	route := poolRoute("apps", "llm", "pool", sharedRef("web"))

	gm := claimingManager(false, route)
	if claimed := gm.listenersClaimedByInferencePools(gw); len(claimed) != 0 {
		t.Errorf("with the extension off, a pool route claimed %v", claimed)
	}
	if got, want := ingressPortsWith(gm, gw), "[http-80:80->80/TCP]"; got != want {
		t.Errorf("ingress service ports = %s, want %s", got, want)
	}

	gm = claimingManager(true, route)
	if claimed := gm.listenersClaimedByInferencePools(gw); !claimed["web"] {
		t.Errorf("with the extension on, the route did not claim its listener: %v", claimed)
	}
}

// The route manager reads the same claims, to tell which ports are served
// directly.
func TestTheRouteManagerReadsTheSameClaims(t *testing.T) {
	gw := sharedGateway(nil, listener("web", v1.HTTPProtocolType, 80, ""))
	outsider := poolRoute("apps", "llm", "pool", sharedRef("web"))
	insider := poolRoute("infra", "llm", "pool", sharedRef("web"))

	h := servingManager([]*v1.Gateway{gw})
	h.namespaceLister = corev1lister.NewNamespaceLister(newIndexer(namespace("infra", nil), namespace("apps", nil)))
	h.servesInferencePools = true
	h.httpRouteLister = sigsv1lister.NewHTTPRouteLister(newIndexer(outsider))
	if claimed := h.claimedListenersOf(gw); len(claimed) != 0 {
		t.Errorf("a route the listener does not take claimed %v", claimed)
	}

	h.httpRouteLister = sigsv1lister.NewHTTPRouteLister(newIndexer(insider))
	if claimed := h.claimedListenersOf(gw); !claimed["web"] {
		t.Errorf("a route the listener takes did not claim it: %v", claimed)
	}
	h.servesInferencePools = false
	if claimed := h.claimedListenersOf(gw); len(claimed) != 0 {
		t.Errorf("with the extension off, a pool route claimed %v", claimed)
	}
}

// twoHostGateway - two HTTP listeners on port 80, told apart by hostname,
// taking routes from every namespace.
func twoHostGateway() *v1.Gateway {
	return sharedGateway(fromNamespaces(v1.NamespacesFromAll, nil),
		listener("web", v1.HTTPProtocolType, 80, "apps.example.com"),
		listener("models", v1.HTTPProtocolType, 80, "models.example.com"))
}

// portManager - a route manager that serves gw and sees routes, the first of
// which it writes the status of; with the routes' backend Service apps/web,
// and serving routes directly when direct is set.
func portManager(direct bool, gw *v1.Gateway, routes ...*v1.HTTPRoute) *HTTPRouteManager {
	h := routeStatusManager(gw, routes...)
	h.namespaceLister = corev1lister.NewNamespaceLister(newIndexer(namespace("infra", nil), namespace("llm", nil), namespace("apps", nil)))
	h.serviceLister = corev1lister.NewServiceLister(newIndexer(&corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: "web"},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.20", Ports: []corev1.ServicePort{{Port: 80}}},
	}))
	if direct {
		h.directPeers = gatewayPeers
	}
	return h
}

// A pool takes its listener's port whole: the other listeners on it, and the
// routes there, lose it. Such a route stayed Accepted=True with nothing
// serving it. It is told now, with the route whose pool has the port.
func TestARouteOnAPortAPoolServesIsToldSo(t *testing.T) {
	gw := twoHostGateway()
	ui := directRoute("ui", 10, nil, "/", func(r *v1.HTTPRoute) { r.Spec.ParentRefs = []v1.ParentReference{sharedRef("web")} })
	llm := poolRoute("llm", "llm-route", "pool", sharedRef("models"))

	for _, mode := range []struct {
		name   string
		direct bool
	}{{"through the ingress service", false}, {"with routes served directly", true}} {
		t.Run(mode.name, func(t *testing.T) {
			h := portManager(mode.direct, gw, ui, llm)
			if err := h.syncHTTPRoute(ui); err != nil {
				t.Fatalf("syncHTTPRoute: %v", err)
			}
			written := writtenRoute(t, h, ui)
			checkCondition(t, ours(t, written), v1.RouteConditionAccepted, metav1.ConditionFalse, v1.RouteReasonUnsupportedValue,
				"listener web does not serve the route: port 80 is served by an InferencePool (HTTPRoute llm/llm-route on listener models)")

			// Without direct routes the Ingress stays: the port coming back
			// to the ingress service finds it there.
			want := 1
			if mode.direct {
				want = 0
			}
			if got := ingressesIn(t, h, "apps"); len(got) != want {
				t.Errorf("got %d Ingresses, want %d", len(got), want)
			}

			// The pool route gone, the route has its listener again.
			h.httpRouteLister = sigsv1lister.NewHTTPRouteLister(newIndexer(written))
			if err := h.syncHTTPRoute(written); err != nil {
				t.Fatalf("syncHTTPRoute: %v", err)
			}
			checkCondition(t, ours(t, writtenRoute(t, h, ui)), v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted, "")
		})
	}
}

// A route that is itself served there, through its pool, is accepted, and
// told what the port leaves out of it.
func TestARouteWithAPoolAndAServiceOnAnHTTPListenerSaysWhatIsLeftOut(t *testing.T) {
	gw := twoHostGateway()
	mixed := directRoute("mixed", 10, nil, "/docs", func(r *v1.HTTPRoute) {
		r.Spec.ParentRefs = []v1.ParentReference{sharedRef("models")}
		r.Spec.Rules = append(r.Spec.Rules, poolRoute("apps", "mixed", "pool", sharedRef("models")).Spec.Rules...)
	})

	for _, direct := range []bool{false, true} {
		h := portManager(direct, gw, mixed)
		if err := h.syncHTTPRoute(mixed); err != nil {
			t.Fatalf("syncHTTPRoute: %v", err)
		}
		checkCondition(t, ours(t, writtenRoute(t, h, mixed)), v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted,
			"listener models: its Service backendRefs are not served: port 80 is served by an InferencePool (HTTPRoute apps/mixed on listener models)")
	}
}

// A route that names no Service loses nothing to the pool: one whose own
// pool is served on another listener of the port is left as it was.
func TestAPoolRouteBesideAnotherIsNotToldOfThePort(t *testing.T) {
	gw := twoHostGateway()
	first := poolRoute("llm", "first", "pool-a", sharedRef("models"))
	second := poolRoute("llm", "second", "pool-b", sharedRef("web"))

	h := portManager(false, gw, second, first)
	if err := h.syncHTTPRoute(second); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	parent := ours(t, writtenRoute(t, h, second))
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted, "")
	for _, c := range parent.Conditions {
		if c.Type == string(v1.RouteConditionAccepted) && strings.Contains(c.Message, "InferencePool") {
			t.Errorf("Accepted message = %q, want nothing about the port", c.Message)
		}
	}
}

// The routes that lose or regain the port are handled again when the pool's
// route comes, changes or goes: nothing else of theirs changed.
func TestAPoolRouteQueuesTheRoutesOfItsGateway(t *testing.T) {
	gw := twoHostGateway()
	ui := directRoute("ui", 10, nil, "/", func(r *v1.HTTPRoute) { r.Spec.ParentRefs = []v1.ParentReference{sharedRef("web")} })
	llm := poolRoute("llm", "llm-route", "pool", sharedRef("models"))
	elsewhere := directRoute("elsewhere", 10, nil, "/", func(r *v1.HTTPRoute) {
		r.Spec.ParentRefs = []v1.ParentReference{{Name: "another-gw"}}
	})

	h := portManager(false, gw, ui, llm, elsewhere)
	h.enqueuePoolNeighbours(llm)
	got := drained(h.queue)
	if !got[HTTPRouteQueueEntry{"apps", "ui"}] || got[HTTPRouteQueueEntry{"apps", "elsewhere"}] {
		t.Errorf("queued %v, want the route on the pool route's Gateway and not the one elsewhere", got)
	}

	// A route without a pool moves no one's port.
	h.enqueuePoolNeighbours(ui)
	if got := drained(h.queue); len(got) != 0 {
		t.Errorf("a route that names no pool queued %v", got)
	}

	// Nor does a pool route while pools are not served.
	h.servesInferencePools = false
	h.enqueuePoolNeighbours(llm)
	if got := drained(h.queue); len(got) != 0 {
		t.Errorf("with the extension off, a pool route queued %v", got)
	}
}
