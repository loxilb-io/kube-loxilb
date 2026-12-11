package loadbalancer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwlister "sigs.k8s.io/gateway-api/pkg/client/listers/apis/v1"

	"github.com/loxilb-io/kube-loxilb/pkg/api"
)

// listenerMove - Gateway llm/gw on 192.168.0.13 and one peer, for a listener
// port that moves between the Gateway's ingress service and a pool.
type listenerMove struct {
	t        *testing.T
	m        *Manager
	gw       *fakeLoxiLB
	services cache.Indexer
}

// newListenerMove - product is the peer's; a gateway keeps one rule for a
// key, as the real one does.
func newListenerMove(t *testing.T, product string) *listenerMove {
	t.Helper()
	gw := newFakeLoxiLB(t, product)
	gw.features = []string{api.FeatureWildcardHost}
	gw.oneRulePerKey = true
	peer := gw.client(t)
	peer.IsAlive = true
	m, _ := addHarness(t, peer)

	h := &listenerMove{t: t, m: m, gw: gw,
		services: cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})}
	m.serviceLister = corelisters.NewServiceLister(h.services)
	m.SetGatewayLister(gwlister.NewGatewayLister(routeIndexer(&gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Namespace: "llm", Name: "gw", UID: types.UID("gw-uid")},
		Spec:       gwv1.GatewaySpec{Addresses: []gwv1.GatewaySpecAddress{{Value: "192.168.0.13"}}},
	})), func() bool { return true })
	return h
}

// ingressService - llm/gw-ingress-service, the Gateway's own, with an L4 rule
// on each of ports.
func ingressService(ports ...int32) *corev1.Service {
	class := addTestClass
	controller := true
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "llm", Name: "gw-ingress-service",
			Annotations: map[string]string{lbModeAnnotation: "onearm"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway", Name: "gw", UID: types.UID("gw-uid"), Controller: &controller,
			}},
		},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, LoadBalancerClass: &class, LoadBalancerIP: "192.168.0.13"},
	}
	for _, p := range ports {
		svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{
			Name: fmt.Sprintf("http-%d", p), Port: p, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt(80), NodePort: 22000 + p,
		})
	}
	return svc
}

// apply - the Service as given, in the API and in the informer's cache.
func (h *listenerMove) apply(svc *corev1.Service) {
	h.t.Helper()
	ctx, services := context.Background(), h.m.kubeClient.CoreV1().Services(svc.Namespace)
	if cur, err := services.Get(ctx, svc.Name, metav1.GetOptions{}); err == nil {
		svc = svc.DeepCopy()
		svc.Status = cur.Status
		if _, err := services.Update(ctx, svc, metav1.UpdateOptions{}); err != nil {
			h.t.Fatalf("update %s: %v", svc.Name, err)
		}
	} else if _, err := services.Create(ctx, svc, metav1.CreateOptions{}); err != nil {
		h.t.Fatalf("create %s: %v", svc.Name, err)
	}
	h.refresh(svc.Name)
}

// remove - the Service is deleted.
func (h *listenerMove) remove(name string) {
	h.t.Helper()
	if err := h.m.kubeClient.CoreV1().Services("llm").Delete(context.Background(), name, metav1.DeleteOptions{}); err != nil {
		h.t.Fatalf("delete %s: %v", name, err)
	}
	h.refresh(name)
}

// refresh - the informer's cache follows the API.
func (h *listenerMove) refresh(name string) {
	h.t.Helper()
	cur, err := h.m.kubeClient.CoreV1().Services("llm").Get(context.Background(), name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		if old, ok, _ := h.services.GetByKey("llm/" + name); ok {
			_ = h.services.Delete(old)
		}
		return
	}
	if err != nil {
		h.t.Fatalf("get %s: %v", name, err)
	}
	_ = h.services.Add(cur)
}

// sync - one sync of the Service, as the worker runs it.
func (h *listenerMove) sync(name string) error {
	h.t.Helper()
	h.refresh(name)
	err := h.m.syncLoadBalancer(LbCacheKey{Namespace: "llm", Name: name})
	h.refresh(name)
	return err
}

// rules - what the gateway holds, as "<rule name>:<port>", sorted.
func (h *listenerMove) rules() string {
	h.gw.mu.Lock()
	defer h.gw.mu.Unlock()
	var rules []string
	for _, rule := range h.gw.rules {
		name, _ := rule["name"].(string)
		rules = append(rules, fmt.Sprintf("%s:%v", ruleOwner(name), rule["port"]))
	}
	sort.Strings(rules)
	return strings.Join(rules, " ")
}

// queued - the Services queued since the last call, sorted.
func (h *listenerMove) queued() string {
	var names []string
	for h.m.queue.Len() > 0 {
		item, _ := h.m.queue.Get()
		h.m.queue.Done(item)
		names = append(names, item.(LbCacheKey).Name)
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

func (h *listenerMove) wantRules(when, want string) {
	h.t.Helper()
	if got := h.rules(); got != want {
		h.t.Errorf("%s the gateway holds [%s], want [%s]", when, got, want)
	}
}

func (h *listenerMove) mustSync(name string) {
	h.t.Helper()
	if err := h.sync(name); err != nil {
		h.t.Fatalf("sync of %s = %v", name, err)
	}
}

// A port that goes back from a pool without inference settings to the
// Gateway's ingress service: the two rules have one key, no host and no path.
// The ingress service's rule is not sent while the pool's is there - the
// gateway would refuse it, and putting it right would take the pool's rule
// off, as the pool's delete would then take the ingress service's. It goes in
// as soon as the pool's Service has had its sync.
func TestAPortBackFromAPoolWithoutInferenceSettingsKeepsARule(t *testing.T) {
	h := newListenerMove(t, api.ProductInferenceGateway)
	h.apply(ingressService(8081))
	h.mustSync("gw-ingress-service")
	h.apply(poolService("a", "", "192.168.0.13", 30001))
	h.mustSync("a-inference")
	h.wantRules("with the port at the pool", "llm_a-inference:8080 llm_gw-ingress-service:8081")
	h.queued()

	// The Gateway manager gives the port back; the pool's Service is still there.
	h.apply(ingressService(8080, 8081))
	if err := h.sync("gw-ingress-service"); !errors.Is(err, errPeersPending) {
		t.Errorf("sync of the ingress service while the pool's rule holds the port = %v, want errPeersPending", err)
	}
	h.wantRules("while the pool's Service is there", "llm_a-inference:8080 llm_gw-ingress-service:8081")
	if _, deletes, _ := h.gw.counts(); deletes != 0 {
		t.Errorf("%d DELETEs while the pool's Service is there, want none", deletes)
	}
	h.queued()

	h.remove("a-inference")
	h.mustSync("a-inference")
	h.wantRules("once the pool's Service is gone", "llm_gw-ingress-service:8081")
	if got := h.queued(); got != "gw-ingress-service" {
		t.Errorf("queued after the pool's sync: [%s], want the ingress service", got)
	}

	h.mustSync("gw-ingress-service")
	h.wantRules("after the ingress service's next sync", "llm_gw-ingress-service:8080 llm_gw-ingress-service:8081")
}

// The other way round, and the pool's Service synced before the ingress
// service has given the port up: the pool's rule waits for the L4 rule
// to go, and no rule is deleted for it.
func TestAPoolWithoutInferenceSettingsWaitsForTheIngressRuleOnItsPort(t *testing.T) {
	h := newListenerMove(t, api.ProductInferenceGateway)
	h.apply(ingressService(8080, 8081))
	h.mustSync("gw-ingress-service")
	h.queued()

	h.apply(poolService("a", "", "192.168.0.13", 30001))
	if err := h.sync("a-inference"); !errors.Is(err, errPeersPending) {
		t.Errorf("sync of the pool's Service while the ingress rule holds the port = %v, want errPeersPending", err)
	}
	h.wantRules("while the ingress service lists the port", "llm_gw-ingress-service:8080 llm_gw-ingress-service:8081")
	h.queued()

	h.apply(ingressService(8081))
	h.mustSync("gw-ingress-service")
	h.wantRules("once the ingress service gave the port up", "llm_gw-ingress-service:8081")
	if got := h.queued(); got != "a-inference" {
		t.Errorf("queued after the ingress service's sync: [%s], want the pool's Service", got)
	}

	h.mustSync("a-inference")
	h.wantRules("after the pool's next sync", "llm_a-inference:8080 llm_gw-ingress-service:8081")
}

// A Service that goes while its rule still waited had no rule on the peer:
// its delete names the key the other Service's rule holds, and must not take
// that rule.
func TestAServiceGoneWhileItWaitedTakesNoRuleWithIt(t *testing.T) {
	h := newListenerMove(t, api.ProductInferenceGateway)
	h.apply(ingressService(8080, 8081))
	h.mustSync("gw-ingress-service")
	h.apply(poolService("a", "", "192.168.0.13", 30001))
	if err := h.sync("a-inference"); !errors.Is(err, errPeersPending) {
		t.Fatalf("sync of the pool's Service = %v, want errPeersPending", err)
	}

	h.remove("a-inference")
	h.mustSync("a-inference")
	h.wantRules("after the waiting Service went", "llm_gw-ingress-service:8080 llm_gw-ingress-service:8081")
	if _, deletes, _ := h.gw.counts(); deletes != 0 {
		t.Errorf("%d DELETEs, want none: the Service had no rule on the peer", deletes)
	}
}

// Plain loxilb keys a rule by its address, port and protocol alone, so there
// any rule on them holds the place.
func TestOnPlainLoxilbARuleWaitsForAnyOtherOnItsAddressAndPort(t *testing.T) {
	h := newListenerMove(t, "")
	h.apply(ingressService(8081))
	h.mustSync("gw-ingress-service")
	h.apply(poolService("a", "", "192.168.0.13", 30001))
	h.mustSync("a-inference")
	h.queued()

	before := posts(h.gw)
	h.apply(ingressService(8080, 8081))
	if err := h.sync("gw-ingress-service"); !errors.Is(err, errPeersPending) {
		t.Errorf("sync of the ingress service while the pool's rule holds the port = %v, want errPeersPending", err)
	}
	for _, body := range h.gw.bodies[before:] {
		if strings.Contains(body, `"port":8080`) {
			t.Errorf("a rule on 8080 was sent while the pool's is there: %s", body)
		}
	}

	h.remove("a-inference")
	h.mustSync("a-inference")
	before = posts(h.gw)
	h.mustSync("gw-ingress-service")
	if n := posts(h.gw) - before; n != 1 || !strings.Contains(h.gw.lastBody(t), `"port":8080`) {
		t.Errorf("%d rules sent after the pool's Service went, want the one on 8080", n)
	}
}
