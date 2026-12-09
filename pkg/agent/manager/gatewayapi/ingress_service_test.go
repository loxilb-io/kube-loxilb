package gatewayapi

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// annotatedGateway - directGateway with annotations.
func annotatedGateway(annotations map[string]string) *v1.Gateway {
	gw := directGateway()
	gw.Annotations = annotations
	return gw
}

// syncedIngressService - the ingress service of gw after a sync.
func syncedIngressService(t *testing.T, gm *GatewayManager, gw *v1.Gateway) *corev1.Service {
	t.Helper()
	if err := gm.createGateway(gw); err != nil {
		t.Fatalf("createGateway: %v", err)
	}
	svc, err := gm.kubeClient.CoreV1().Services(gw.Namespace).Get(context.Background(), gw.Name+"-ingress-service", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("no ingress service: %v", err)
	}
	return svc
}

// serviceWrites - how many times the Services were created or updated.
func serviceWrites(gm *GatewayManager) int {
	n := 0
	for _, action := range gm.kubeClient.(*fake.Clientset).Actions() {
		if action.GetResource().Resource == "services" && (action.GetVerb() == "create" || action.GetVerb() == "update") {
			n++
		}
	}
	return n
}

// saidOn - the events recorded so far.
func saidOn(events *record.FakeRecorder) []string {
	var said []string
	for {
		select {
		case e := <-events.Events:
			said = append(said, e)
		default:
			return said
		}
	}
}

// handEdit - svc as someone other than its Gateway leaves it.
func handEdit(t *testing.T, gm *GatewayManager, svc *corev1.Service, edit func(*corev1.Service)) {
	t.Helper()
	edit(svc)
	if _, err := gm.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestIngressServiceTrafficPolicy(t *testing.T) {
	for _, tc := range []struct {
		value   string
		want    corev1.ServiceExternalTrafficPolicy
		invalid string
	}{
		{"", corev1.ServiceExternalTrafficPolicyTypeCluster, ""},
		{"Cluster", corev1.ServiceExternalTrafficPolicyTypeCluster, ""},
		{"cluster", corev1.ServiceExternalTrafficPolicyTypeCluster, ""},
		{"Local", corev1.ServiceExternalTrafficPolicyTypeLocal, ""},
		{"local", corev1.ServiceExternalTrafficPolicyTypeLocal, ""},
		{" LOCAL ", corev1.ServiceExternalTrafficPolicyTypeLocal, ""},
		{"node", corev1.ServiceExternalTrafficPolicyTypeCluster, "node"},
		{"true", corev1.ServiceExternalTrafficPolicyTypeCluster, "true"},
	} {
		gw := annotatedGateway(map[string]string{externalTrafficPolicyAnnotation: tc.value})
		if got, invalid := ingressServiceTrafficPolicy(gw); got != tc.want || invalid != tc.invalid {
			t.Errorf("%q: policy %s, invalid %q; want %s, %q", tc.value, got, invalid, tc.want, tc.invalid)
		}
	}
	if got, invalid := ingressServiceTrafficPolicy(directGateway()); got != corev1.ServiceExternalTrafficPolicyTypeCluster || invalid != "" {
		t.Errorf("no annotation: policy %s, invalid %q", got, invalid)
	}
}

// The ingress service's loxilb.io/ annotations are its Gateway's for as long
// as it is there. They were the Gateway's of the moment it was made: a
// Gateway annotated afterwards kept the rule it had.
func TestTheIngressServiceKeepsItsGatewaysAnnotations(t *testing.T) {
	gw := annotatedGateway(map[string]string{
		"loxilb.io/lbmode": "onearm",
		"example.com/team": "infra",
		"kubectl.kubernetes.io/last-applied-configuration": "{v1}",
	})
	gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})

	svc := syncedIngressService(t, gm, gw)
	for k, want := range map[string]string{
		"loxilb.io/lbmode": "onearm", "example.com/team": "infra",
		"kubectl.kubernetes.io/last-applied-configuration": "{v1}",
		"gateway-api-controller":                           "loxilb.io/loxilb", "parent-gateway": "gw", "ipam-address": "10.0.0.10",
	} {
		if svc.Annotations[k] != want {
			t.Errorf("a new ingress service has %s = %q, want %q", k, svc.Annotations[k], want)
		}
	}

	// Someone notes something on the Service, and puts a loxilb.io/
	// annotation there by hand.
	svc.Annotations["example.net/noted-by"] = "another controller"
	svc.Annotations["loxilb.io/timeout"] = "60"
	if _, err := gm.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	// The Gateway takes one more, changes one, and is applied again.
	gw.Annotations["loxilb.io/useproxyprotov2"] = "yes"
	gw.Annotations["loxilb.io/lbmode"] = "fullnat"
	gw.Annotations["kubectl.kubernetes.io/last-applied-configuration"] = "{v2}"
	svc = syncedIngressService(t, gm, gw)
	for k, want := range map[string]string{
		"loxilb.io/useproxyprotov2": "yes",
		"loxilb.io/lbmode":          "fullnat",
		"example.com/team":          "infra",
		"example.net/noted-by":      "another controller",
		// Not the load-balancer manager's to read: as it was.
		"kubectl.kubernetes.io/last-applied-configuration": "{v1}",
		"gateway-api-controller":                           "loxilb.io/loxilb", "parent-gateway": "gw", "ipam-address": "10.0.0.10",
	} {
		if svc.Annotations[k] != want {
			t.Errorf("after the Gateway changed, %s = %q, want %q", k, svc.Annotations[k], want)
		}
	}
	if v, ok := svc.Annotations["loxilb.io/timeout"]; ok {
		t.Errorf("loxilb.io/timeout = %q stayed on the Service; the Gateway does not have it", v)
	}

	// The Gateway drops one.
	delete(gw.Annotations, "loxilb.io/useproxyprotov2")
	svc = syncedIngressService(t, gm, gw)
	if v, ok := svc.Annotations["loxilb.io/useproxyprotov2"]; ok {
		t.Errorf("loxilb.io/useproxyprotov2 = %q stayed after the Gateway dropped it", v)
	}
	if svc.Annotations["loxilb.io/lbmode"] != "fullnat" || svc.Annotations["example.net/noted-by"] != "another controller" {
		t.Errorf("annotations after the Gateway dropped one: %v", svc.Annotations)
	}
}

// The ingress service has the externalTrafficPolicy its Gateway asks for. It
// was Cluster whatever the Gateway said, and one set on the Service by hand
// was gone when the Service was made again.
func TestTheIngressServiceTakesItsGatewaysTrafficPolicy(t *testing.T) {
	local := map[string]string{externalTrafficPolicyAnnotation: "Local"}

	t.Run("a new one", func(t *testing.T) {
		gw := annotatedGateway(local)
		gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
		if svc := syncedIngressService(t, gm, gw); svc.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyTypeLocal {
			t.Errorf("externalTrafficPolicy = %q, want Local", svc.Spec.ExternalTrafficPolicy)
		}
	})

	t.Run("without the annotation it is left to the API server", func(t *testing.T) {
		gw := directGateway()
		gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
		if svc := syncedIngressService(t, gm, gw); svc.Spec.ExternalTrafficPolicy != "" {
			t.Errorf("externalTrafficPolicy = %q, want it unset as before", svc.Spec.ExternalTrafficPolicy)
		}
	})

	t.Run("it follows the Gateway", func(t *testing.T) {
		gw := directGateway()
		gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
		svc := syncedIngressService(t, gm, gw)
		// As the API server sets it.
		svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyTypeCluster
		if _, err := gm.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}

		gw.Annotations = map[string]string{externalTrafficPolicyAnnotation: "local"}
		if svc := syncedIngressService(t, gm, gw); svc.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyTypeLocal {
			t.Errorf("externalTrafficPolicy = %q after the Gateway asked for Local", svc.Spec.ExternalTrafficPolicy)
		}
		if svc := syncedIngressService(t, gm, gw); svc.Annotations[externalTrafficPolicyAnnotation] != "local" {
			t.Errorf("the Service does not carry the Gateway's annotation: %v", svc.Annotations)
		}

		delete(gw.Annotations, externalTrafficPolicyAnnotation)
		if svc := syncedIngressService(t, gm, gw); svc.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyTypeCluster {
			t.Errorf("externalTrafficPolicy = %q after the Gateway dropped the annotation, want Cluster", svc.Spec.ExternalTrafficPolicy)
		}
	})

	t.Run("one set on the Service by hand goes", func(t *testing.T) {
		gw := directGateway()
		gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
		svc := syncedIngressService(t, gm, gw)
		svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyTypeLocal
		if _, err := gm.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		if svc := syncedIngressService(t, gm, gw); svc.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyTypeCluster {
			t.Errorf("externalTrafficPolicy = %q, want the Gateway's Cluster", svc.Spec.ExternalTrafficPolicy)
		}
	})

	t.Run("a value that is no policy is Cluster, and said on the Gateway", func(t *testing.T) {
		gw := annotatedGateway(local)
		gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
		events := record.NewFakeRecorder(10)
		gm.eventRecorder = events
		syncedIngressService(t, gm, gw)
		select {
		case e := <-events.Events:
			t.Fatalf("event for a valid policy: %s", e)
		default:
		}

		gw.Annotations[externalTrafficPolicyAnnotation] = "node"
		if svc := syncedIngressService(t, gm, gw); svc.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyTypeCluster {
			t.Errorf("externalTrafficPolicy = %q for a value that is no policy, want Cluster", svc.Spec.ExternalTrafficPolicy)
		}
		select {
		case e := <-events.Events:
			if !strings.Contains(e, reasonInvalidTrafficPolicy) || !strings.Contains(e, `"node"`) {
				t.Errorf("event = %s", e)
			}
		default:
			t.Error("no event on the Gateway")
		}
	})
}

// A sync that finds the ingress service as its Gateway asks writes nothing:
// the load-balancer manager is told of every write.
func TestAnIngressServiceInLineIsNotWritten(t *testing.T) {
	for name, annotations := range map[string]map[string]string{
		"no annotations": nil,
		"Local":          {externalTrafficPolicyAnnotation: "Local", "loxilb.io/lbmode": "onearm", "example.com/team": "infra"},
		"Cluster":        {externalTrafficPolicyAnnotation: "Cluster"},
		"no policy":      {externalTrafficPolicyAnnotation: "node"},
	} {
		t.Run(name, func(t *testing.T) {
			gw := annotatedGateway(annotations)
			gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
			svc := syncedIngressService(t, gm, gw)
			// Left unset, which is Cluster, and then as the API server
			// fills it in.
			gm.kubeClient.(*fake.Clientset).ClearActions()
			syncedIngressService(t, gm, gw)
			if n := serviceWrites(gm); n != 0 {
				t.Errorf("wrote the Service %d times with its policy %q", n, svc.Spec.ExternalTrafficPolicy)
			}
			if svc.Spec.ExternalTrafficPolicy == "" {
				svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyTypeCluster
			}
			for i := range svc.Spec.Ports {
				svc.Spec.Ports[i].NodePort = int32(30000 + i)
			}
			if _, err := gm.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			gm.kubeClient.(*fake.Clientset).ClearActions()

			// The Gateway is applied again with nothing of the Service's
			// changed.
			if gw.Annotations != nil {
				gw.Annotations["kubectl.kubernetes.io/last-applied-configuration"] = "{v2}"
			}
			syncedIngressService(t, gm, gw)
			syncedIngressService(t, gm, gw)
			if n := serviceWrites(gm); n != 0 {
				t.Errorf("wrote the Service %d times over two syncs with nothing to change", n)
			}
		})
	}
}

// A change to the ingress service queues its Gateway, which puts back what
// was changed: a Service that is not a Gateway's own does not.
func TestAChangeToTheIngressServiceQueuesItsGateway(t *testing.T) {
	gw := directGateway()
	gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
	svc := syncedIngressService(t, gm, gw)

	gm.enqueueServiceGateway(svc)
	gm.enqueueServiceGateway(tombstone(svc))
	if item := queued(t, gm.queue); item != "infra/gw" {
		t.Errorf("queued %v, want the Gateway's key", item)
	}
	if gm.queue.Len() != 0 {
		t.Errorf("%d more queued, want the Gateway once", gm.queue.Len())
	}

	// A Service the Gateway controls under another name, one of the
	// ingress service's name that is not the Gateway's, and one of another
	// Gateway that is gone.
	other := svc.DeepCopy()
	other.Name = "gw-something-else"
	unowned := svc.DeepCopy()
	unowned.OwnerReferences = nil
	orphan := svc.DeepCopy()
	orphan.Name = "gone-ingress-service"
	orphan.OwnerReferences[0].Name = "gone"
	for _, s := range []*corev1.Service{other, unowned, orphan} {
		gm.enqueueServiceGateway(s)
	}
	if gm.queue.Len() != 0 {
		t.Errorf("queued %d Gateways for Services that are not an ingress service of one", gm.queue.Len())
	}
}

// The ingress service says whose it is where kubectl describe shows it: the
// label the Gateway API asks of what is made for a Gateway, and Kubernetes'
// label for what manages an object. A Service made before them takes them.
func TestTheIngressServiceIsLabelledWithItsGateway(t *testing.T) {
	gw := directGateway()
	gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
	want := map[string]string{
		"implementation":                         "kube-loxilb",
		"gateway.networking.k8s.io/gateway-name": "gw",
		"app.kubernetes.io/managed-by":           "kube-loxilb",
	}

	svc := syncedIngressService(t, gm, gw)
	if !maps.Equal(svc.Labels, want) {
		t.Errorf("a new ingress service has labels %v, want %v", svc.Labels, want)
	}

	// As an earlier kube-loxilb made it, and with a label of someone else's.
	handEdit(t, gm, svc, func(svc *corev1.Service) {
		svc.Labels = map[string]string{"implementation": "kube-loxilb", "example.com/team": "infra"}
	})
	want["example.com/team"] = "infra"
	if svc = syncedIngressService(t, gm, gw); !maps.Equal(svc.Labels, want) {
		t.Errorf("an ingress service made before the labels has %v, want %v", svc.Labels, want)
	}

	// Changed and taken off by hand.
	handEdit(t, gm, svc, func(svc *corev1.Service) {
		svc.Labels[gatewayNameLabel] = "another"
		delete(svc.Labels, managedByLabel)
	})
	if svc = syncedIngressService(t, gm, gw); !maps.Equal(svc.Labels, want) {
		t.Errorf("after its labels were changed by hand it has %v, want %v", svc.Labels, want)
	}

	gm.kubeClient.(*fake.Clientset).ClearActions()
	syncedIngressService(t, gm, gw)
	if n := serviceWrites(gm); n != 0 {
		t.Errorf("wrote the labelled Service %d times with nothing to change", n)
	}
}

// What is put on the ingress service by hand goes, and the Service says so
// in an event: what was changed, which Gateway sets it, and that it is
// changed there. Nothing else tells the one who put it there why it is gone.
func TestWhatIsSetOnTheIngressServiceFromItsGatewayIsSaidOnIt(t *testing.T) {
	gw := annotatedGateway(map[string]string{"loxilb.io/lbmode": "onearm"})
	gm := gatewayTestManager(t, nil, []*v1.Gateway{gw})
	events := record.NewFakeRecorder(20)
	gm.eventRecorder = events

	svc := syncedIngressService(t, gm, gw)
	if said := saidOn(events); len(said) != 0 {
		t.Fatalf("events for a Service that was made, not changed: %v", said)
	}

	handEdit(t, gm, svc, func(svc *corev1.Service) {
		svc.Annotations["loxilb.io/timeout"] = "60"
		svc.Annotations["loxilb.io/lbmode"] = "fullnat"
		svc.Annotations["example.net/note"] = "kept"
		svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyTypeLocal
		delete(svc.Labels, managedByLabel)
	})
	svc = syncedIngressService(t, gm, gw)
	want := "Normal SetFromGateway annotation loxilb.io/lbmode set, annotation loxilb.io/timeout removed, " +
		"externalTrafficPolicy set to Cluster, label app.kubernetes.io/managed-by set: " +
		"Gateway infra/gw sets this Service's loxilb.io/ annotations and externalTrafficPolicy. " +
		"Change them on the Gateway; the policy is its loxilb.io/external-traffic-policy annotation"
	if said := saidOn(events); len(said) != 1 || said[0] != want {
		t.Errorf("events:\n %s\nwant one:\n %s", strings.Join(said, "\n "), want)
	}

	// The Gateway's own change is said the same way: the Service cannot
	// tell the two apart, and what it says is so for both.
	gw.Annotations[externalTrafficPolicyAnnotation] = "Local"
	svc = syncedIngressService(t, gm, gw)
	if said := saidOn(events); len(said) != 1 ||
		!strings.Contains(said[0], "annotation loxilb.io/external-traffic-policy set, externalTrafficPolicy set to Local: Gateway infra/gw ") {
		t.Errorf("events after the Gateway asked for Local: %v", said)
	}

	// In line: nothing to say.
	syncedIngressService(t, gm, gw)
	if said := saidOn(events); len(said) != 0 {
		t.Errorf("events for a Service that was not written: %v", said)
	}

	// Its ports are put back without one: with direct routes they come and
	// go with the routes.
	handEdit(t, gm, svc, func(svc *corev1.Service) { svc.Spec.Ports[0].Port++ })
	gm.kubeClient.(*fake.Clientset).ClearActions()
	if back := syncedIngressService(t, gm, gw); back.Spec.Ports[0].Port != svc.Spec.Ports[0].Port-1 {
		t.Errorf("port %d was not put back", back.Spec.Ports[0].Port)
	}
	if said, n := saidOn(events), serviceWrites(gm); len(said) != 0 || n != 1 {
		t.Errorf("%d writes and events %v for ports alone, want one write and no event", n, said)
	}

	// More than an event should list.
	svc = syncedIngressService(t, gm, gw)
	handEdit(t, gm, svc, func(svc *corev1.Service) {
		for i := 0; i < mostChangesSaid+3; i++ {
			svc.Annotations[fmt.Sprintf("loxilb.io/x%02d", i)] = "y"
		}
	})
	syncedIngressService(t, gm, gw)
	said := saidOn(events)
	if len(said) != 1 || strings.Count(said[0], " removed") != mostChangesSaid ||
		!strings.Contains(said[0], fmt.Sprintf("annotation loxilb.io/x%02d removed, and 3 more: Gateway", mostChangesSaid-1)) {
		t.Errorf("events for %d changes: %v", mostChangesSaid+3, said)
	}
}
