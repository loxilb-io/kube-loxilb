package loadbalancer

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/loxilb-io/kube-loxilb/pkg/agent/config"
)

// localNode - a node with an IPv4 and an IPv6 address.
func localNode(name, v4, v6 string, ready bool) *corev1.Node {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeInternalIP, Address: v4},
				{Type: corev1.NodeInternalIP, Address: v6},
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}},
		},
	}
}

// localPod - a pod of namespace infra on a node, as the pods a selector
// lists.
func localPod(name, hostIP string, podLabels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "infra", Name: name, Labels: podLabels},
		Status:     corev1.PodStatus{HostIP: hostIP, PodIP: "10.42.0.1"},
	}
}

// localService - LoadBalancer Service infra/gw-ingress-service with
// externalTrafficPolicy Local and no selector.
func localService() *corev1.Service {
	class := addTestClass
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "infra", Name: "gw-ingress-service"},
		Spec: corev1.ServiceSpec{
			Type:                  corev1.ServiceTypeLoadBalancer,
			LoadBalancerClass:     &class,
			ExternalTrafficPolicy: corev1.ServiceExternalTrafficPolicyTypeLocal,
		},
	}
}

// localSlice - an EndpointSlice of infra/gw-ingress-service.
func localSlice(name string, family discoveryv1.AddressType, endpoints ...discoveryv1.Endpoint) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "infra", Name: name,
			Labels: map[string]string{discoveryv1.LabelServiceName: "gw-ingress-service"},
		},
		AddressType: family,
		Endpoints:   endpoints,
	}
}

// endpointOn - an endpoint on a node; no node when the name is empty.
func endpointOn(node, addr string, ready bool) discoveryv1.Endpoint {
	ep := endpointAt(ready, addr)
	if node != "" {
		ep.NodeName = &node
	}
	return ep
}

// localManager - a manager that knows four nodes, the last not ready, and
// the given Services, EndpointSlices and pods.
func localManager(objs ...interface{}) *Manager {
	var services, slices, nodes []interface{}
	var pods []runtime.Object
	for _, obj := range objs {
		switch o := obj.(type) {
		case *corev1.Service:
			services = append(services, obj)
		case *discoveryv1.EndpointSlice:
			slices = append(slices, obj)
		case *corev1.Pod:
			pods = append(pods, o)
		}
	}
	for i, ready := range []bool{true, true, true, false} {
		nodes = append(nodes, localNode(fmt.Sprintf("n%d", i+1), fmt.Sprintf("192.168.1.%d", i+1), fmt.Sprintf("fd00::%d", i+1), ready))
	}
	return &Manager{
		kubeClient:          fake.NewSimpleClientset(pods...),
		networkConfig:       &config.NetworkConfig{},
		lbCache:             LbCacheTable{},
		serviceLister:       corelisters.NewServiceLister(routeIndexer(services...)),
		nodeLister:          corelisters.NewNodeLister(routeIndexer(nodes...)),
		endpointSliceLister: discoverylisters.NewEndpointSliceLister(routeIndexer(slices...)),
		queue:               testQueue(),
	}
}

// A Service with externalTrafficPolicy Local and no selector is sent to the
// nodes its EndpointSlices name. Listed by its empty selector, it had every
// pod of its namespace, and their nodes for endpoints: n3 here, where its
// node port answers nothing.
func TestALocalServiceWithoutASelectorIsSentToItsEndpointsNodes(t *testing.T) {
	svc := localService()
	m := localManager(svc,
		localSlice("v4", discoveryv1.AddressTypeIPv4,
			endpointOn("n2", "10.42.2.5", true),
			endpointOn("n1", "10.42.1.5", true),
			endpointOn("n1", "10.42.1.6", true),
			endpointOn("n3", "10.42.3.5", false),
			endpointOn("n4", "10.42.4.5", true),
			endpointOn("gone", "10.42.9.5", true),
			endpointOn("", "203.0.113.7", true)),
		localSlice("v6", discoveryv1.AddressTypeIPv6, endpointOn("n3", "fd42::5", true)),
		// Pods of the namespace that are not the Service's.
		localPod("other-a", "192.168.1.3", nil),
		localPod("other-b", "192.168.1.1", nil))

	got, err := m.getEndpoints(svc, false, false, false, "ipv4", "")
	if err != nil {
		t.Fatalf("getEndpoints: %v", err)
	}
	if want := "[192.168.1.1 192.168.1.2]"; fmt.Sprint(got) != want {
		t.Errorf("endpoints = %v, want %s: the ready nodes that hold a ready endpoint, each once", got, want)
	}

	// The endpoints of the other family are in its slices.
	got, err = m.getEndpoints(svc, false, false, false, "ipv6", "")
	if err != nil {
		t.Fatalf("getEndpoints for IPv6: %v", err)
	}
	if want := "[fd00::3]"; fmt.Sprint(got) != want {
		t.Errorf("IPv6 endpoints = %v, want %s", got, want)
	}

	// An IPv6 address in front of IPv4 endpoints.
	if got, _ := m.getEndpoints(svc, false, false, false, "ipv6to4", ""); fmt.Sprint(got) != "[192.168.1.1 192.168.1.2]" {
		t.Errorf("ipv6to4 endpoints = %v, want the IPv4 ones", got)
	}

	// The nodes a node label leaves.
	if got, _ := m.sliceLocalEndpoints(svc, "ipv4", []string{"192.168.1.2", "192.168.1.3"}); fmt.Sprint(got) != "[192.168.1.2]" {
		t.Errorf("endpoints among the matched nodes = %v, want [192.168.1.2]", got)
	}
}

// With no ready endpoint on a node there is none to send to, whatever pods
// the namespace has.
func TestALocalServiceWithoutASelectorAndNoEndpointHasNone(t *testing.T) {
	for name, slices := range map[string][]interface{}{
		"no slice":                nil,
		"none ready":              {localSlice("v4", discoveryv1.AddressTypeIPv4, endpointOn("n1", "10.42.1.5", false))},
		"none on a node":          {localSlice("v4", discoveryv1.AddressTypeIPv4, endpointOn("", "203.0.113.7", true))},
		"another Service's slice": {otherServicesSlice()},
	} {
		t.Run(name, func(t *testing.T) {
			svc := localService()
			m := localManager(append([]interface{}{svc, localPod("other", "192.168.1.3", nil)}, slices...)...)
			if got, err := m.getEndpoints(svc, false, false, false, "ipv4", ""); err == nil || len(got) != 0 {
				t.Errorf("endpoints = %v, err = %v, want none and an error", got, err)
			}
		})
	}
}

func otherServicesSlice() *discoveryv1.EndpointSlice {
	slice := localSlice("other", discoveryv1.AddressTypeIPv4, endpointOn("n1", "10.42.1.5", true))
	slice.Labels[discoveryv1.LabelServiceName] = "another"
	return slice
}

// A Service with a selector is sent to the nodes of the pods it selects, as
// before, and one with externalTrafficPolicy Cluster to every node.
func TestOtherServicesKeepTheirEndpoints(t *testing.T) {
	selecting := localService()
	selecting.Spec.Selector = map[string]string{"app": "web"}
	m := localManager(selecting,
		localSlice("v4", discoveryv1.AddressTypeIPv4, endpointOn("n1", "10.42.1.5", true)),
		localPod("web", "192.168.1.2", map[string]string{"app": "web"}),
		localPod("other", "192.168.1.3", nil))
	if got, _ := m.getEndpoints(selecting, false, false, false, "ipv4", ""); fmt.Sprint(got) != "[192.168.1.2]" {
		t.Errorf("endpoints of a Service with a selector = %v, want its pod's node", got)
	}

	cluster := localService()
	cluster.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyTypeCluster
	if got, _ := m.getEndpoints(cluster, false, false, false, "ipv4", ""); len(got) != 3 {
		t.Errorf("endpoints with externalTrafficPolicy Cluster = %v, want the three ready nodes", got)
	}
}

// A change to the EndpointSlices of a Service that is sent to the nodes they
// name queues it: nothing of the Service changes when its endpoints move.
func TestAnEndpointSliceQueuesTheLocalServiceItNames(t *testing.T) {
	slice := localSlice("v4", discoveryv1.AddressTypeIPv4, endpointOn("n1", "10.42.1.5", true))

	m := localManager(localService())
	m.enqueueLocalServiceOfSlice(slice)
	m.enqueueLocalServiceOfSlice(cache.DeletedFinalStateUnknown{Key: "infra/v4", Obj: slice})
	if m.queue.Len() != 1 {
		t.Fatalf("queued %d, want the Service once", m.queue.Len())
	}
	if item, _ := m.queue.Get(); item != (LbCacheKey{Namespace: "infra", Name: "gw-ingress-service"}) {
		t.Errorf("queued %v", item)
	}

	for name, mutate := range map[string]func(*corev1.Service){
		"with a selector":               func(s *corev1.Service) { s.Spec.Selector = map[string]string{"app": "web"} },
		"externalTrafficPolicy Cluster": func(s *corev1.Service) { s.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyTypeCluster },
		"not a LoadBalancer":            func(s *corev1.Service) { s.Spec.Type = corev1.ServiceTypeNodePort },
	} {
		t.Run(name, func(t *testing.T) {
			svc := localService()
			mutate(svc)
			m := localManager(svc)
			m.enqueueLocalServiceOfSlice(slice)
			if m.queue.Len() != 0 {
				t.Errorf("queued a Service that does not read its slices")
			}
		})
	}

	// A slice of no Service, or of one that is gone.
	m = localManager()
	m.enqueueLocalServiceOfSlice(slice)
	m.enqueueLocalServiceOfSlice(&discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: "infra", Name: "bare"}})
	if m.queue.Len() != 0 {
		t.Errorf("queued %d for slices without a Service", m.queue.Len())
	}
}
