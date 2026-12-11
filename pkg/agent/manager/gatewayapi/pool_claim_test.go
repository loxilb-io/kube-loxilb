package gatewayapi

import (
	"fmt"
	"testing"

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
