package gatewayapi

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	corev1lister "k8s.io/client-go/listers/core/v1"
	netlister "k8s.io/client-go/listers/networking/v1"
	k8stesting "k8s.io/client-go/testing"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

const conflictOnMode = `{"generation":3,"owner":"llm/older-1a2b3c4d","differ":["mode"],"paths":1}`

// conflictManager - statusManager for route on webGateway, synced once so
// that its Ingresses are there, with the loxilb-ingress pods lx-a and lx-b
// and the Ingresses others, as the informer has them.
func conflictManager(t *testing.T, route *v1.HTTPRoute, others ...*netv1.Ingress) *HTTPRouteManager {
	t.Helper()
	h := statusManager(route, webGateway())
	h.podLister = corev1lister.NewPodLister(newIndexer(
		loxilbIngressPod("lx-a", "10.0.0.1", true), loxilbIngressPod("lx-b", "10.0.0.2", true)))
	objs := make([]interface{}, 0, len(others))
	for _, ing := range others {
		objs = append(objs, ing)
	}
	h.ingressLister = netlister.NewIngressLister(newIndexer(objs...))
	if err := h.syncHTTPRoute(route); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	return h
}

// olderRouteIngress - the Ingress of another route, older, of namespace llm.
func olderRouteIngress() *netv1.Ingress {
	ing := ownedIngress("older-1a2b3c4d", "older")
	return ing
}

// noteOn - write notes on the route's Ingress for a listener of web-gw, as
// loxilb-ingress pods would, with the Ingress at generation.
func noteOn(t *testing.T, h *HTTPRouteManager, listener string, generation int64, notes map[string]string) {
	t.Helper()
	ingresses := h.kubeClient.NetworkingV1().Ingresses("llm")
	list, err := ingresses.List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		ing := &list.Items[i]
		if ing.Annotations["parent-listener"] != listener {
			continue
		}
		ing.Generation = generation
		for pod, note := range notes {
			ing.Annotations[clientCertConflictAnnotationPrefix+pod] = note
		}
		if _, err := ingresses.Update(context.Background(), ing, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("the route has no Ingress for listener %s", listener)
}

// acceptedMessage - the message of the Accepted condition the route has after
// a sync, which has to be True with reason Accepted. With nothing to say, it
// is the reason.
func acceptedMessage(t *testing.T, h *HTTPRouteManager, route *v1.HTTPRoute) string {
	t.Helper()
	current := writtenRoute(t, h, route)
	if err := h.syncHTTPRoute(current); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	parent := ours(t, writtenRoute(t, h, route))
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted, "")
	for _, c := range parent.Conditions {
		if c.Type == string(v1.RouteConditionAccepted) {
			return c.Message
		}
	}
	return ""
}

// A loxilb-ingress pod that leaves the HTTPS paths of a route's Ingress out
// says so on the Ingress, and the route is told under the listener the
// Ingress is for, with the route whose setting port 443 follows. The route
// stays accepted. A note is read from a pod that is there, about the Ingress
// as it is now, and only when it is what a pod writes.
func TestARouteIsToldWhatLoxilbIngressLeavesOut(t *testing.T) {
	const told = "Accepted; listener https: loxilb-ingress does not install its HTTPS paths: " +
		"port 443 follows the client certificate setting of "
	cases := []struct {
		name       string
		generation int64
		notes      map[string]string
		want       string
	}{
		{"one pod says it", 3, map[string]string{"lx-a": conflictOnMode},
			told + "HTTPRoute llm/older, and this route asks for a different mode"},
		{"both pods say it", 3, map[string]string{"lx-a": conflictOnMode, "lx-b": conflictOnMode},
			told + "HTTPRoute llm/older, and this route asks for a different mode"},
		{"two things differ", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"llm/older-1a2b3c4d","differ":["mode","client CA"],"paths":2}`},
			told + "HTTPRoute llm/older, and this route asks for a different mode and client CA"},
		{"three things differ", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"llm/older-1a2b3c4d","differ":["mode","client CA","CN check"],"paths":2}`},
			told + "HTTPRoute llm/older, and this route asks for a different mode, client CA and CN check"},
		{"nothing is named", 3, map[string]string{"lx-a": `{"generation":3,"owner":"llm/older-1a2b3c4d","paths":1}`},
			told + "HTTPRoute llm/older, and this route asks for a different one"},
		{"the port follows an Ingress no route made", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"llm/by-hand","differ":["client CA"],"paths":1}`},
			told + "Ingress llm/by-hand, and this route asks for a different client CA"},
		{"the port follows an Ingress that is not there", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"apps/gone","differ":["CN check"],"paths":1}`},
			told + "Ingress apps/gone, and this route asks for a different CN check"},
		{"the first pod's is about an older generation", 3,
			map[string]string{"lx-a": `{"generation":2,"owner":"llm/by-hand","differ":["mode"],"paths":1}`, "lx-b": conflictOnMode},
			told + "HTTPRoute llm/older, and this route asks for a different mode"},

		{"the pod is gone", 3, map[string]string{"lx-gone": conflictOnMode}, "Accepted"},
		{"an older generation", 4, map[string]string{"lx-a": conflictOnMode, "lx-b": conflictOnMode}, "Accepted"},
		{"not JSON", 3, map[string]string{"lx-a": "mode"}, "Accepted"},
		{"no owner", 3, map[string]string{"lx-a": `{"generation":3,"differ":["mode"],"paths":1}`}, "Accepted"},
		{"an owner that is no Ingress", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"llm/older; see http://example.com","differ":["mode"],"paths":1}`}, "Accepted"},
		{"something else than a setting differs", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"llm/older-1a2b3c4d","differ":["mode; and more"],"paths":1}`}, "Accepted"},
		{"too long", 3,
			map[string]string{"lx-a": `{"generation":3,"owner":"llm/older-1a2b3c4d","differ":["mode"],"paths":1,"more":"` + strings.Repeat("x", 1024) + `"}`}, "Accepted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			route := webRoute()
			h := conflictManager(t, route, olderRouteIngress(),
				&netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "llm", Name: "by-hand"}})
			noteOn(t, h, "https", c.generation, c.notes)

			if got := acceptedMessage(t, h, route); got != c.want {
				t.Errorf("Accepted message = %q, want %q", got, c.want)
			}
		})
	}
}

// The note of a listener's Ingress is said with what else the listener
// leaves out of the route, and under each parentRef that selects it.
func TestWhatLoxilbIngressLeavesOutIsSaidWithTheListenersOtherNotes(t *testing.T) {
	route := webRoute()
	route.Annotations["external-backend-service"] = "true"
	route.Spec.ParentRefs = []v1.ParentReference{sectionRef("https"), {Name: "web-gw"}}
	route.Spec.ParentRefs[0].Name = "web-gw"
	h := conflictManager(t, route, olderRouteIngress())
	noteOn(t, h, "https", 3, map[string]string{"lx-a": conflictOnMode})

	if err := h.syncHTTPRoute(writtenRoute(t, h, route)); err != nil {
		t.Fatalf("syncHTTPRoute: %v", err)
	}
	written := writtenRoute(t, h, route)
	if len(written.Status.Parents) != 2 {
		t.Fatalf("parents: %+v", written.Status.Parents)
	}
	const left = "listener https: annotations external-backend-service are not carried to its Ingress llm/web-"
	const told = "; loxilb-ingress does not install its HTTPS paths: port 443 follows the client certificate setting of " +
		"HTTPRoute llm/older, and this route asks for a different mode"
	for _, parent := range written.Status.Parents {
		checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted, left)
		checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted, told)
		for _, c := range parent.Conditions {
			if c.Type == string(v1.RouteConditionAccepted) && strings.Count(c.Message, "listener https: ") != 1 {
				t.Errorf("listener https is named more than once in %q", c.Message)
			}
		}
	}
}

// A route with an Ingress in its own namespace and one in its Gateway's has
// two that do not carry the same client certificate annotations, so one can
// be left out for the other. That is said of the Ingresses, which is where
// they differ.
func TestARouteWhoseOwnIngressesDifferIsToldWhich(t *testing.T) {
	route := webRoute()
	own := ownedIngress("web-https-elsewhere", "web")
	own.Namespace = "infra"
	own.Annotations[routeNamespaceAnnotation] = "llm"
	h := conflictManager(t, route, own)
	noteOn(t, h, "https", 3, map[string]string{
		"lx-a": `{"generation":3,"owner":"infra/web-https-elsewhere","differ":["mode"],"paths":1}`})

	got := acceptedMessage(t, h, route)
	if !strings.Contains(got, "port 443 follows the client certificate setting of this route's Ingress infra/web-https-elsewhere, "+
		"and its Ingress llm/web-") || !strings.HasSuffix(got, " asks for a different mode") {
		t.Errorf("Accepted message = %q, want it to name both of the route's Ingresses", got)
	}
}

// An Ingress this manager changes is a new generation of it, which no pod
// has looked at: what the pods said of the one before is not said of it.
func TestWhatWasSaidOfAnIngressIsNotSaidOfItsNextGeneration(t *testing.T) {
	route := webRoute()
	h := conflictManager(t, route, olderRouteIngress())
	noteOn(t, h, "https", 3, map[string]string{"lx-a": conflictOnMode})
	if got := acceptedMessage(t, h, route); !strings.Contains(got, "does not install") {
		t.Fatalf("Accepted message = %q: the note is not read to begin with", got)
	}

	// As the API server does: a spec that changes is a new generation.
	h.kubeClient.(*fake.Clientset).PrependReactor("update", "ingresses",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			action.(k8stesting.UpdateAction).GetObject().(*netv1.Ingress).Generation++
			return false, nil, nil
		})
	changed := writtenRoute(t, h, route)
	changed.Spec.Hostnames = hostnames("shop.example.com", "cart.example.com")
	if _, err := h.sigsClient.GatewayV1().HTTPRoutes("llm").Update(context.Background(), changed, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := acceptedMessage(t, h, route); got != "Accepted" {
		t.Errorf("Accepted message = %q after the Ingress changed, want nothing more until a pod looks at it", got)
	}
	for _, ing := range ingressesIn(t, h, "llm") {
		if ing.Annotations["parent-listener"] == "https" && ing.Annotations[clientCertConflictAnnotationPrefix+"lx-a"] != conflictOnMode {
			t.Errorf("the pod's note is gone from the Ingress: %v", ing.Annotations)
		}
	}
}

// An Ingress whose update fails is as it was, and so is what the pods said of
// it: the route keeps being told while the update is tried again.
func TestWhatWasSaidOfAnIngressStaysWhileItsUpdateFails(t *testing.T) {
	route := webRoute()
	h := conflictManager(t, route, olderRouteIngress())
	noteOn(t, h, "https", 3, map[string]string{"lx-a": conflictOnMode})
	told := acceptedMessage(t, h, route)
	if !strings.Contains(told, "does not install") {
		t.Fatalf("Accepted message = %q: the note is not read to begin with", told)
	}

	h.kubeClient.(*fake.Clientset).PrependReactor("update", "ingresses",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewServiceUnavailable("the API server is away")
		})
	changed := writtenRoute(t, h, route)
	changed.Spec.Hostnames = hostnames("shop.example.com", "cart.example.com")
	if err := h.syncHTTPRoute(changed); err == nil {
		t.Fatalf("a sync whose Ingress updates fail reported none")
	}
	parent := ours(t, writtenRoute(t, h, route))
	checkCondition(t, parent, v1.RouteConditionAccepted, metav1.ConditionTrue, v1.RouteReasonAccepted, told)
}

// What the pods say of an Ingress is theirs to say: a route's own annotation
// of that name is not carried to the Ingress it gets, and the route is told.
func TestARoutesOwnNoteIsNotCarriedToItsIngress(t *testing.T) {
	route := webRoute()
	route.Annotations[clientCertConflictAnnotationPrefix+"lx-a"] = `{"generation":0,"owner":"llm/older-1a2b3c4d","differ":["mode"],"paths":1}`
	route.Annotations[programmedAnnotationPrefix+"lx-a"] = "0"
	h := conflictManager(t, route, olderRouteIngress())

	for name, ing := range ingressesIn(t, h, "llm") {
		for key := range ing.Annotations {
			if loxilbIngressNote(key) {
				t.Errorf("Ingress %s carries the route's %s", name, key)
			}
		}
		if ing.Annotations["loxilb.io/epselect"] != "hash" {
			t.Errorf("Ingress %s lost the route's other annotations: %v", name, ing.Annotations)
		}
	}
	got := acceptedMessage(t, h, route)
	if strings.Contains(got, "does not install") {
		t.Errorf("Accepted message = %q: the route's own annotation was read as a pod's", got)
	}
	if !strings.Contains(got, "annotations "+clientCertConflictAnnotationPrefix+"lx-a, "+programmedAnnotationPrefix+"lx-a are not carried") {
		t.Errorf("Accepted message = %q, want it to say what was not carried", got)
	}
}

// The route of an Ingress is looked at again when a note on the Ingress
// comes, changes or goes, and not for anything else the pods write there.
func TestANoteThatComesOrGoesQueuesItsRoute(t *testing.T) {
	plain := func() *netv1.Ingress {
		ing := routeIngress("llm", "web-1", "https", true)
		ing.Generation = 3
		ing.Annotations[programmedAnnotationPrefix+"lx-b"] = "3"
		return ing
	}
	noted := func(note string) *netv1.Ingress {
		ing := plain()
		ing.Annotations[clientCertConflictAnnotationPrefix+"lx-a"] = note
		return ing
	}
	marked := plain()
	marked.Annotations[programmedAnnotationPrefix+"lx-a"] = "3"
	next := noted(conflictOnMode)
	next.Generation = 4
	nextPlain := plain()
	nextPlain.Generation = 4
	byHand := noted(conflictOnMode)
	delete(byHand.Annotations, "gateway-api-controller")
	inOwnNamespace := noted(conflictOnMode)
	delete(inOwnNamespace.Annotations, routeNamespaceAnnotation)

	route := HTTPRouteQueueEntry{"apps", "web"}
	cases := []struct {
		name     string
		old, cur *netv1.Ingress
		want     interface{}
	}{
		{"a note comes", plain(), noted(conflictOnMode), route},
		{"a note goes", noted(conflictOnMode), plain(), route},
		{"a note changes", noted(conflictOnMode), noted(`{"generation":3,"owner":"llm/other","differ":["mode"],"paths":1}`), route},
		{"an Ingress with a note is seen first", nil, noted(conflictOnMode), route},
		{"a noted Ingress gets a new generation", noted(conflictOnMode), next, route},
		{"the route is in the Ingress's namespace", plain(), inOwnNamespace, HTTPRouteQueueEntry{"llm", "web"}},

		{"nothing changes", noted(conflictOnMode), noted(conflictOnMode), nil},
		{"a pod marks the Ingress programmed", plain(), marked, nil},
		{"an Ingress without a note gets a new generation", plain(), nextPlain, nil},
		{"an Ingress without a note is seen first", nil, plain(), nil},
		{"the Ingress is not a route's", plain(), byHand, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &HTTPRouteManager{gatewayProvider: "loxilb.io/loxilb", queue: testQueue()}
			var old interface{}
			if c.old != nil {
				old = c.old
			}
			h.ingressNoted(old, c.cur)
			if got := queued(t, h.queue); got != c.want {
				t.Errorf("queued %v, want %v", got, c.want)
			}
		})
	}
}

// A note is read while its pod is there, and the Ingress can be seen with it
// before the pod is: the routes a pod's notes are about are looked at again
// when the pod comes and when it goes, and no others.
func TestALoxilbIngressPodThatComesOrGoesQueuesTheRoutesItNoted(t *testing.T) {
	notedBy := func(name, route, pod string) *netv1.Ingress {
		ing := ownedIngress(name, route)
		ing.Annotations[clientCertConflictAnnotationPrefix+pod] = conflictOnMode
		return ing
	}
	marked := ownedIngress("served-1", "served")
	marked.Annotations[programmedAnnotationPrefix+"lx-a"] = "1"
	byHand := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "llm", Name: "by-hand",
		Annotations: map[string]string{clientCertConflictAnnotationPrefix + "lx-a": conflictOnMode}}}
	elsewhere := notedBy("apps-far-1", "far", "lx-a")
	elsewhere.Annotations[routeNamespaceAnnotation] = "apps"

	for name, event := range map[string]interface{}{
		"comes or goes":             loxilbIngressPod("lx-a", "10.0.0.1", true),
		"went, unseen by the watch": tombstone(loxilbIngressPod("lx-a", "10.0.0.1", true)),
	} {
		t.Run(name, func(t *testing.T) {
			h := &HTTPRouteManager{gatewayProvider: "loxilb.io/loxilb", queue: testQueue()}
			h.ingressLister = netlister.NewIngressLister(newIndexer(
				notedBy("web-1", "web", "lx-a"), notedBy("other-1", "other", "lx-b"), marked, byHand, elsewhere))

			h.loxilbIngressPodCameOrWent(event)
			got := drained(h.queue)
			want := map[HTTPRouteQueueEntry]bool{{"llm", "web"}: true, {"apps", "far"}: true}
			if len(got) != len(want) {
				t.Fatalf("queued %v, want %v", got, want)
			}
			for route := range want {
				if !got[route] {
					t.Errorf("queued %v, want %v", got, want)
				}
			}
		})
	}

	h := &HTTPRouteManager{gatewayProvider: "loxilb.io/loxilb", queue: testQueue()}
	h.loxilbIngressPodCameOrWent(&corev1.Service{})
	if h.queue.Len() != 0 {
		t.Errorf("something that is no pod queued a route")
	}
}

func TestDifferentSetting(t *testing.T) {
	for want, differ := range map[string][]string{
		"a different one":                          nil,
		"a different mode":                         {"mode"},
		"a different client CA and CN check":       {"client CA", "CN check"},
		"a different mode, client CA and CN check": {"mode", "client CA", "CN check"},
	} {
		if got := differentSetting(differ); got != want {
			t.Errorf("differentSetting(%v) = %q, want %q", differ, got, want)
		}
	}
}
