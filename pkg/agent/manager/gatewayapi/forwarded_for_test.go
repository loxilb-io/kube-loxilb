package gatewayapi

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1lister "k8s.io/client-go/listers/core/v1"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
	sigs_v1_lister "sigs.k8s.io/gateway-api/pkg/client/listers/apis/v1"
)

// featuredPod - a loxilb-ingress pod that lists features, or has no such
// annotation when features is "-".
func featuredPod(name, features string) *corev1.Pod {
	pod := loxilbIngressPod(name, "10.0.0.1", true)
	if features != "-" {
		pod.Annotations = map[string]string{ingressFeaturesAnnotation: features}
	}
	return pod
}

func podObjects(pods ...*corev1.Pod) []interface{} {
	objs := make([]interface{}, 0, len(pods))
	for _, pod := range pods {
		objs = append(objs, pod)
	}
	return objs
}

func asking(gw *v1.Gateway, value string) *v1.Gateway {
	gw.Annotations = map[string]string{forwardedForAnnotation: value}
	return gw
}

// A Gateway that asks for forwarded-for has it written on its routes'
// Ingresses, on every listener, while no loxilb-ingress pod is without it in
// what it lists. While one is, it is not written and the route is told. A
// route's own annotation stays as the route has it, and decides for that
// route.
func TestForwardedForIsWrittenWhileLoxilbIngressReadsIt(t *testing.T) {
	const notListed = "the Gateway's loxilb.io/forwarded-for is not applied: "
	const lxB = "loxilb-ingress pod kube-system/lx-b does not list forwarded-for in the loxilb.io/ingress-features annotation"
	cases := []struct {
		name    string
		gateway string // the Gateway's annotation; "" for none
		route   string // the route's; "" for none
		pods    []*corev1.Pod
		// want - what each Ingress carries; "" for no annotation.
		want string
		// told - what each listener is told; "" for nothing.
		told string
	}{
		{"nobody asks", "", "", []*corev1.Pod{featuredPod("lx-a", "forwarded-for")}, "", ""},
		{"the Gateway asks and every pod lists it", "true", "",
			[]*corev1.Pod{featuredPod("lx-a", "forwarded-for"), featuredPod("lx-b", "response-headers, forwarded-for")}, "true", ""},
		{"the Gateway asks and a pod does not list it", "true", "",
			[]*corev1.Pod{featuredPod("lx-a", "forwarded-for"), featuredPod("lx-b", "-")}, "", notListed + lxB},
		{"the Gateway asks and a pod lists something like it", "true", "",
			[]*corev1.Pod{featuredPod("lx-a", "forwarded-for"), featuredPod("lx-b", "forwarded-for-v2")}, "", notListed + lxB},
		{"the Gateway asks and no pod lists it", "true", "",
			[]*corev1.Pod{featuredPod("lx-b", ""), featuredPod("lx-a", "-")}, "",
			notListed + "loxilb-ingress pods kube-system/lx-a, kube-system/lx-b do not list forwarded-for in the loxilb.io/ingress-features annotation"},
		{"the Gateway asks and there is no pod", "true", "", nil, "true", ""},
		{"the Gateway's annotation says something else than true", "True", "",
			[]*corev1.Pod{featuredPod("lx-a", "forwarded-for")}, "", ""},

		{"the route asks", "", "true", []*corev1.Pod{featuredPod("lx-a", "forwarded-for")}, "true", ""},
		{"the route asks and a pod does not list it", "", "true",
			[]*corev1.Pod{featuredPod("lx-a", "forwarded-for"), featuredPod("lx-b", "-")}, "true",
			"its loxilb.io/forwarded-for is not applied on every loxilb-ingress pod: " + lxB},
		{"the route says no to what its Gateway asks", "true", "false",
			[]*corev1.Pod{featuredPod("lx-a", "forwarded-for")}, "false", ""},
		{"the route says no and a pod does not list it", "true", "false", []*corev1.Pod{featuredPod("lx-a", "-")}, "false", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gw, route := webGateway(), webRoute()
			if c.gateway != "" {
				asking(gw, c.gateway)
			}
			if c.route != "" {
				route.Annotations[forwardedForAnnotation] = c.route
			}
			h := statusManager(route, gw)
			h.podLister = corev1lister.NewPodLister(newIndexer(podObjects(c.pods...)...))

			want := "Accepted"
			if c.told != "" {
				want += "; listener http: " + c.told + "; listener https: " + c.told
			}
			if got := acceptedMessage(t, h, route); got != want {
				t.Errorf("the route is told\n  %s\nwant\n  %s", got, want)
			}
			ingresses := ingressesIn(t, h, "llm")
			if len(ingresses) != 2 {
				t.Fatalf("got %d Ingresses, want one for each listener", len(ingresses))
			}
			for name, ing := range ingresses {
				if got, has := ing.Annotations[forwardedForAnnotation]; got != c.want || has != (c.want != "") {
					t.Errorf("Ingress %s carries %q (%v), want %q", name, got, has, c.want)
				}
				if ing.Annotations["loxilb.io/epselect"] != "hash" {
					t.Errorf("Ingress %s lost the route's other annotations: %v", name, ing.Annotations)
				}
			}
		})
	}
}

// A pod on its way out is not waited for: during a roll-out of a build that
// reads the annotation, the pods being replaced do not hold it back.
func TestAPodOnItsWayOutDoesNotHoldForwardedForBack(t *testing.T) {
	leaving := featuredPod("lx-old", "-")
	now := metav1.NewTime(time.Now())
	leaving.DeletionTimestamp = &now

	route := webRoute()
	h := statusManager(route, asking(webGateway(), "true"))
	h.podLister = corev1lister.NewPodLister(newIndexer(featuredPod("lx-new", "forwarded-for"), leaving))

	if got := acceptedMessage(t, h, route); got != "Accepted" {
		t.Errorf("the route is told %q", got)
	}
	for name, ing := range ingressesIn(t, h, "llm") {
		if ing.Annotations[forwardedForAnnotation] != "true" {
			t.Errorf("Ingress %s does not carry it: %v", name, ing.Annotations)
		}
	}
}

// While a lone pod is replaced there is, for a moment, none but the one on
// its way out: the Ingresses keep the annotation, so neither that pod nor
// the one that comes serves a request without it.
func TestForwardedForStaysWhileTheLonePodIsReplaced(t *testing.T) {
	leaving := featuredPod("lx-old", "forwarded-for")
	now := metav1.NewTime(time.Now())
	leaving.DeletionTimestamp = &now

	route := webRoute()
	h := statusManager(route, asking(webGateway(), "true"))
	h.podLister = corev1lister.NewPodLister(newIndexer(leaving))

	if got := acceptedMessage(t, h, route); got != "Accepted" {
		t.Errorf("the route is told %q", got)
	}
	for name, ing := range ingressesIn(t, h, "llm") {
		if ing.Annotations[forwardedForAnnotation] != "true" {
			t.Errorf("Ingress %s does not carry it: %v", name, ing.Annotations)
		}
	}
}

// The annotation comes off the Ingresses when a pod stops listing it, and
// goes back on when every pod lists it again: the Ingress is updated in
// place, and what the loxilb-ingress pods wrote on it stays.
func TestForwardedForFollowsWhatThePodsList(t *testing.T) {
	route := webRoute()
	h := statusManager(route, asking(webGateway(), "true"))
	sync := func(pods ...*corev1.Pod) map[string]string {
		t.Helper()
		h.podLister = corev1lister.NewPodLister(newIndexer(podObjects(pods...)...))
		if err := h.syncHTTPRoute(writtenRoute(t, h, route)); err != nil {
			t.Fatalf("syncHTTPRoute: %v", err)
		}
		carried := map[string]string{}
		for name, ing := range ingressesIn(t, h, "llm") {
			carried[name] = ing.Annotations[forwardedForAnnotation]
		}
		return carried
	}

	for name, got := range sync(featuredPod("lx-a", "forwarded-for")) {
		if got != "true" {
			t.Fatalf("Ingress %s carries %q at first", name, got)
		}
	}
	created := ingressActions(h, "create")
	for name, got := range sync(featuredPod("lx-a", "forwarded-for"), featuredPod("lx-b", "-")) {
		if got != "" {
			t.Errorf("Ingress %s still carries %q beside a pod that does not list it", name, got)
		}
	}
	for name, got := range sync(featuredPod("lx-a", "forwarded-for"), featuredPod("lx-b", "forwarded-for")) {
		if got != "true" {
			t.Errorf("Ingress %s carries %q once every pod lists it", name, got)
		}
	}
	if ingressActions(h, "create") != created || ingressActions(h, "delete") != 0 {
		t.Errorf("an Ingress was made anew: %d creates, %d deletes", ingressActions(h, "create")-created, ingressActions(h, "delete"))
	}
}

// The Gateway's is not written on a direct-loadbalance Ingress, where
// loxilb-ingress refuses it, and the route is told.
func TestForwardedForIsNotWrittenOnADirectLoadBalanceIngress(t *testing.T) {
	route := webRoute()
	route.Annotations["loxilb.io/direct-loadbalance-service"] = "web"
	h := statusManager(route, asking(webGateway(), "true"))
	h.podLister = corev1lister.NewPodLister(newIndexer(featuredPod("lx-a", "forwarded-for")))

	const told = "the Gateway's loxilb.io/forwarded-for is not applied: loxilb-ingress does not take it on a direct-loadbalance Ingress"
	if got, want := acceptedMessage(t, h, route), "Accepted; listener http: "+told+"; listener https: "+told; got != want {
		t.Errorf("the route is told\n  %s\nwant\n  %s", got, want)
	}
	for name, ing := range ingressesIn(t, h, "llm") {
		if _, has := ing.Annotations[forwardedForAnnotation]; has {
			t.Errorf("Ingress %s carries it: %v", name, ing.Annotations)
		}
	}
}

// A listener served by direct rules has no Ingress to carry the annotation,
// and its rules are sent without forwarded_for: the route is told there, and
// not on the listener its Ingress serves.
func TestForwardedForIsNotAppliedByDirectRules(t *testing.T) {
	gw := asking(directGateway(), "true")
	route := directRoute("shop", 10, hostnames("shop.example.com"), "/api")
	ingressService := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "infra", Name: "gw-ingress-service",
		Annotations: map[string]string{"gateway-api-controller": "loxilb.io/loxilb", "parent-gateway": "gw"}},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 443}}}}

	h := statusManager(route, gw)
	h.httpRouteLister = sigs_v1_lister.NewHTTPRouteLister(newIndexer(route))
	h.namespaceLister = corev1lister.NewNamespaceLister(newIndexer(namespace("apps", nil), namespace("infra", nil)))
	h.serviceLister = corev1lister.NewServiceLister(newIndexer(ingressService))
	h.referenceGrants = staticGrants()
	h.directPeers = gatewayPeers
	h.podLister = corev1lister.NewPodLister(newIndexer(featuredPod("lx-a", "forwarded-for")))

	const want = "Accepted; listener http: the Gateway's loxilb.io/forwarded-for is not applied: " +
		"the listener is served by direct rules, which are sent without it"
	if got := acceptedMessage(t, h, route); got != want {
		t.Errorf("the route is told\n  %s\nwant\n  %s", got, want)
	}
	got := ingressesIn(t, h, "infra")
	if len(got) != 1 {
		t.Fatalf("got %d Ingresses, want the HTTPS listener's only", len(got))
	}
	for name, ing := range got {
		if ing.Annotations[forwardedForAnnotation] != "true" {
			t.Errorf("Ingress %s of the HTTPS listener does not carry it: %v", name, ing.Annotations)
		}
	}
}

// What a route's Ingresses carry follows its Gateway's annotation, which
// changes without the Gateway's generation, and what the loxilb-ingress pods
// list. Only the routes it is asked of are queued for a pod.
func TestForwardedForChangesQueueTheRoutes(t *testing.T) {
	plain := webRoute()
	own := webRoute()
	own.Name = "own"
	own.Annotations[forwardedForAnnotation] = "true"
	other := webRoute()
	other.Name = "other"
	other.Spec.ParentRefs = []v1.ParentReference{{Name: "asking-gw"}}
	refused := webRoute()
	refused.Name = "refused"
	refused.Spec.ParentRefs = []v1.ParentReference{{Name: "asking-gw"}}
	refused.Annotations[forwardedForAnnotation] = "false"

	askingGw := asking(webGateway(), "true")
	askingGw.Name = "asking-gw"
	manager := func() *HTTPRouteManager {
		return withRouteObjects(httpRouteTestManager(), []*v1.HTTPRoute{plain, own, other, refused}, webGateway(), askingGw)
	}
	entry := func(name string) HTTPRouteQueueEntry { return HTTPRouteQueueEntry{"llm", name} }
	check := func(t *testing.T, h *HTTPRouteManager, want ...string) {
		t.Helper()
		got := drained(h.queue)
		if len(got) != len(want) {
			t.Errorf("queued %v, want %v", got, want)
			return
		}
		for _, name := range want {
			if !got[entry(name)] {
				t.Errorf("queued %v, want %v", got, want)
			}
		}
	}

	t.Run("a Gateway begins to ask", func(t *testing.T) {
		h := manager()
		h.gatewayUpdated(webGateway(), asking(webGateway(), "true"))
		check(t, h, "web", "own")
	})
	t.Run("a Gateway asks no more", func(t *testing.T) {
		h := manager()
		h.gatewayUpdated(asking(webGateway(), "true"), webGateway())
		check(t, h, "web", "own")
	})
	t.Run("another annotation of a Gateway changes", func(t *testing.T) {
		h := manager()
		noted := webGateway()
		noted.Annotations = map[string]string{"example.com/note": "x"}
		h.gatewayUpdated(webGateway(), noted)
		check(t, h)
	})
	t.Run("a pod comes", func(t *testing.T) {
		h := manager()
		h.loxilbIngressFeaturesChanged(nil, featuredPod("lx-a", "forwarded-for"))
		check(t, h, "own", "other")
	})
	t.Run("a pod goes", func(t *testing.T) {
		h := manager()
		h.loxilbIngressFeaturesChanged(nil, tombstone(featuredPod("lx-a", "forwarded-for")))
		check(t, h, "own", "other")
	})
	t.Run("a pod begins to list it", func(t *testing.T) {
		h := manager()
		h.loxilbIngressFeaturesChanged(featuredPod("lx-a", "-"), featuredPod("lx-a", "forwarded-for"))
		check(t, h, "own", "other")
	})
	t.Run("a pod begins to go", func(t *testing.T) {
		h := manager()
		leaving := featuredPod("lx-a", "forwarded-for")
		now := metav1.NewTime(time.Now())
		leaving.DeletionTimestamp = &now
		h.loxilbIngressFeaturesChanged(featuredPod("lx-a", "forwarded-for"), leaving)
		check(t, h, "own", "other")
	})
	t.Run("a pod changes otherwise", func(t *testing.T) {
		h := manager()
		ready := featuredPod("lx-a", "forwarded-for")
		ready.Status.PodIP = "10.0.0.9"
		h.loxilbIngressFeaturesChanged(featuredPod("lx-a", "forwarded-for"), ready)
		check(t, h)
	})
	t.Run("something that is no pod", func(t *testing.T) {
		h := manager()
		h.loxilbIngressFeaturesChanged(nil, &corev1.Service{})
		check(t, h)
	})
}

func TestListsIngressFeature(t *testing.T) {
	for features, want := range map[string]bool{
		"forwarded-for":                     true,
		"response-headers,forwarded-for":    true,
		" forwarded-for , response-headers": true,
		"-":                                 false, // no annotation
		"":                                  false,
		"forwarded-for-v2":                  false,
		"x-forwarded-for":                   false,
		"Forwarded-For":                     false,
	} {
		if got := listsIngressFeature(featuredPod("lx-a", features), ingressFeatureForwardedFor); got != want {
			t.Errorf("a pod listing %q: %v, want %v", features, got, want)
		}
	}
}
