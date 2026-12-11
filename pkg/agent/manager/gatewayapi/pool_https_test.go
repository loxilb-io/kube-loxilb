package gatewayapi

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1lister "k8s.io/client-go/listers/core/v1"

	infv1 "sigs.k8s.io/gateway-api-inference-extension/api/v1"
	v1 "sigs.k8s.io/gateway-api/apis/v1"
	sigsv1lister "sigs.k8s.io/gateway-api/pkg/client/listers/apis/v1"
)

// portalGateway - a Gateway as a platform makes its own: three HTTPS
// listeners on one port, told apart by hostname, taking routes from every
// namespace.
func portalGateway() *v1.Gateway {
	return sharedGateway(fromNamespaces(v1.NamespacesFromAll, nil),
		withCertificate(listener("https", v1.HTTPSProtocolType, 443, "ui.example.com"), "cert"),
		withCertificate(listener("https-workloads", v1.HTTPSProtocolType, 443, "*.example.com"), "cert"),
		withCertificate(listener("https-inference", v1.HTTPSProtocolType, 443, "*.inference.example.com"), "cert"))
}

// routeStatusManager - a route manager that serves gw and sees routes, the
// first of which it writes the status of.
func routeStatusManager(gw *v1.Gateway, routes ...*v1.HTTPRoute) *HTTPRouteManager {
	h := statusManager(routes[0], gw)
	objs := make([]interface{}, 0, len(routes))
	for _, route := range routes {
		objs = append(objs, route)
	}
	h.httpRouteLister = sigsv1lister.NewHTTPRouteLister(newIndexer(objs...))
	h.namespaceLister = corev1lister.NewNamespaceLister(newIndexer(namespace("infra", nil), namespace("llm", nil)))
	h.referenceGrants = staticGrants()
	return h
}

// A pool's rule does not terminate TLS, so on an HTTPS listener it would
// answer in plain HTTP. The pool is not served there, and is told why.
func TestPoolIsNotServedOnAnHTTPSListener(t *testing.T) {
	m := reconcileManager(testPool(nil))
	createGateway(t, m, otherTeamsGateway("loxilb.io/loxilb", withCertificate(
		v1.Listener{Name: "https", Port: 443, Protocol: v1.HTTPSProtocolType, AllowedRoutes: fromNamespaces(v1.NamespacesFromAll, nil)}, "cert")))
	team := v1.Namespace("team")
	m.httpRouteLister = sigsv1lister.NewHTTPRouteLister(newIndexer(
		poolRoute("llm", "llm-route", "vllm-qwen3", v1.ParentReference{Name: "team-gw", Namespace: &team})))

	if err := m.reconcile("llm", "vllm-qwen3"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if services := ownedServices(t, m); len(services) != 0 {
		t.Fatalf("a Service was made on an HTTPS listener: %v", serviceNames(services))
	}
	accepted := poolCondition(t, m, string(infv1.InferencePoolConditionAccepted))
	if accepted.Status != metav1.ConditionFalse || accepted.Reason != string(infv1.InferencePoolReasonHTTPRouteNotAccepted) ||
		!strings.Contains(accepted.Message, "listener https is HTTPS") || !strings.Contains(accepted.Message, "does not terminate TLS") {
		t.Errorf("Accepted = %s/%s %q, want False/HTTPRouteNotAccepted saying the listener is HTTPS", accepted.Status, accepted.Reason, accepted.Message)
	}
}

// A Service made for a pool on a listener that is HTTPS - by a version that
// served pools there - goes, and the port with it returns to the ingress
// service.
func TestAPoolServiceOnAnHTTPSListenerIsRemoved(t *testing.T) {
	ctx := context.Background()
	m := reconcileManager(testPool(nil))
	if err := m.reconcile("llm", "vllm-qwen3"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if services := ownedServices(t, m); len(services) != 1 {
		t.Fatalf("want one Service on the HTTP listener, got %v", serviceNames(services))
	}

	gw, err := m.sigsClient.GatewayV1().Gateways("llm").Get(ctx, "inference-gw", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get gateway: %v", err)
	}
	gw.Spec.Listeners[0] = withCertificate(v1.Listener{Name: "http", Port: 443, Protocol: v1.HTTPSProtocolType}, "cert")
	if _, err := m.sigsClient.GatewayV1().Gateways("llm").Update(ctx, gw, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update gateway: %v", err)
	}

	if err := m.reconcile("llm", "vllm-qwen3"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if services := ownedServices(t, m); len(services) != 0 {
		t.Errorf("the Service stayed on an HTTPS listener: %v", serviceNames(services))
	}
	accepted := poolCondition(t, m, string(infv1.InferencePoolConditionAccepted))
	if accepted.Status != metav1.ConditionFalse || !strings.Contains(accepted.Message, "listener http is HTTPS") {
		t.Errorf("Accepted = %s %q, want False saying the listener is HTTPS", accepted.Status, accepted.Message)
	}
}

// A route that attaches to an HTTPS listener and an HTTP one has its pool
// served on the HTTP one, whichever the Gateway lists first.
func TestPoolIsServedOnTheHTTPListenerPastAnHTTPSOne(t *testing.T) {
	m := reconcileManager(testPool(nil))
	all := fromNamespaces(v1.NamespacesFromAll, nil)
	createGateway(t, m, otherTeamsGateway("loxilb.io/loxilb",
		withCertificate(v1.Listener{Name: "https", Port: 443, Protocol: v1.HTTPSProtocolType, AllowedRoutes: all}, "cert"),
		v1.Listener{Name: "http", Port: 8080, Protocol: v1.HTTPProtocolType, AllowedRoutes: all}))
	team := v1.Namespace("team")
	m.httpRouteLister = sigsv1lister.NewHTTPRouteLister(newIndexer(
		poolRoute("llm", "llm-route", "vllm-qwen3", v1.ParentReference{Name: "team-gw", Namespace: &team})))

	if err := m.reconcile("llm", "vllm-qwen3"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	services := ownedServices(t, m)
	if len(services) != 1 || services[0].Spec.Ports[0].Port != 8080 {
		t.Fatalf("want one Service on the HTTP listener (8080), got %+v", services)
	}
}

// So a pool route on one HTTPS listener takes nothing from the ingress
// service: the port, and the other listeners on it, stay where they were.
func TestTheIngressServiceKeepsAnHTTPSPortAPoolRouteAsksFor(t *testing.T) {
	gw := portalGateway()
	route := poolRoute("llm", "llm", "pool", sharedRef("https-inference"))
	route.Spec.Hostnames = hostnames("m1.inference.example.com")

	gm := claimingManager(true, route)
	if claimed := gm.listenersClaimedByInferencePools(gw); len(claimed) != 0 {
		t.Errorf("a pool route on an HTTPS listener claimed %v", claimed)
	}
	if got, want := ingressPortsWith(gm, gw), "[https-443:443->443/TCP]"; got != want {
		t.Errorf("ingress service ports = %s, want %s", got, want)
	}
}

// The route is told as well: it attaches by the spec, and nothing serves it.
func TestAPoolRouteOnAnHTTPSListenerIsNotAccepted(t *testing.T) {
	gw := portalGateway()
	route := poolRoute("llm", "llm", "pool", sharedRef("https-inference"))
	route.Spec.Hostnames = hostnames("m1.inference.example.com")

	h := routeStatusManager(gw, route)
	if err := h.syncHTTPRoute(route); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	parent := ours(t, writtenRoute(t, h, route))
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionFalse, v1.RouteReasonUnsupportedValue,
		"listener https-inference does not serve the route: it is HTTPS")
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionFalse, v1.RouteReasonUnsupportedValue, "does not terminate TLS")
	for _, namespace := range []string{"llm", "infra"} {
		if got := ingressesIn(t, h, namespace); len(got) != 0 {
			t.Errorf("Ingresses in %s: %d, want none", namespace, len(got))
		}
	}
}

// A route with a Service backend as well keeps that part: its Ingress is
// made, and the status says what the listener leaves out.
func TestARouteWithAServiceAndAPoolOnAnHTTPSListenerSaysSo(t *testing.T) {
	gw := portalGateway()
	route := poolRoute("llm", "llm", "pool", sharedRef("https-inference"))
	route.Spec.Hostnames = hostnames("m1.inference.example.com")
	port := v1.PortNumber(80)
	prefix, path := v1.PathMatchPathPrefix, "/docs"
	route.Spec.Rules = append(route.Spec.Rules, v1.HTTPRouteRule{
		Matches:     []v1.HTTPRouteMatch{{Path: &v1.HTTPPathMatch{Type: &prefix, Value: &path}}},
		BackendRefs: []v1.HTTPBackendRef{{BackendRef: v1.BackendRef{BackendObjectReference: v1.BackendObjectReference{Name: "web", Port: &port}}}},
	})

	h := routeStatusManager(gw, route)
	if err := h.syncHTTPRoute(route); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	// In the Gateway's namespace, where an HTTPS listener's certificate is.
	if got := ingressesIn(t, h, "infra"); len(got) != 1 {
		t.Fatalf("got %d Ingresses for the Service backend, want 1", len(got))
	}
	parent := ours(t, writtenRoute(t, h, route))
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted,
		"listener https-inference: its InferencePool backendRefs are not served: it is HTTPS")
}

// A route on an HTTP listener too is accepted, served there, and told which
// listener does not serve it.
func TestAPoolRouteServedOverHTTPSaysWhichListenerDoesNot(t *testing.T) {
	all := fromNamespaces(v1.NamespacesFromAll, nil)
	gw := sharedGateway(all,
		withCertificate(listener("https", v1.HTTPSProtocolType, 443, "models.example.com"), "cert"),
		listener("http", v1.HTTPProtocolType, 80, "models.example.com"))
	infra := v1.Namespace("infra")
	route := poolRoute("llm", "llm", "pool", v1.ParentReference{Name: "gw", Namespace: &infra})

	h := routeStatusManager(gw, route)
	if err := h.syncHTTPRoute(route); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	parent := ours(t, writtenRoute(t, h, route))
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted,
		"listener https does not serve the route: it is HTTPS")

	// And the Gateway manager leaves the HTTP listener to the pool, not the
	// HTTPS one.
	gm := claimingManager(true, route)
	if claimed := gm.listenersClaimedByInferencePools(gw); !claimed["http"] || claimed["https"] {
		t.Errorf("claimed = %v, want the HTTP listener only", claimed)
	}
}
