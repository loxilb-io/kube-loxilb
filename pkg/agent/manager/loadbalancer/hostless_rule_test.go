package loadbalancer

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/loxilb-io/kube-loxilb/pkg/agent/config"
	"github.com/loxilb-io/kube-loxilb/pkg/api"
)

// inferenceModel - an inference rule as it is built for a Service: a path on
// its listener, and no host.
func inferenceModel() api.LoadBalancerModel {
	return api.LoadBalancerModel{
		Service: api.LoadBalancerService{
			ExternalIP: "10.0.0.1", Port: 8080, Protocol: "tcp", Mode: api.LBModeFullProxy,
			Sel: api.LbSelCHWBL, PathPrefix: "/", PathMatchMode: api.PathMatchModePrefix,
			AIArgs: api.AIArgs{ModelName: "qwen3-32b"},
		},
		Endpoints: []api.LoadBalancerEndpoint{{EndpointIP: "10.1.0.1", TargetPort: 8000, Weight: 1}},
	}
}

// underItsExternalIP - the rule as peers got it before it lost its host.
func underItsExternalIP(lb api.LoadBalancerModel) api.LoadBalancerModel {
	lb.Service.Host = lb.Service.ExternalIP
	return lb
}

// The DELETEs that name inferenceModel's rule under each of its keys, and the
// version feature of a gateway that is sent it without a host.
const (
	inferenceRuleDelete  = "/netlox/v1/config/loadbalancer/hosturl/any/externalipaddress/10.0.0.1/port/8080/protocol/tcp"
	externalIPRuleDelete = "/netlox/v1/config/loadbalancer/hosturl/10.0.0.1/externalipaddress/10.0.0.1/port/8080/protocol/tcp"
	hostlessPeerFeature  = api.FeatureWildcardHost
)

// callsOf - the load-balancer requests a fake has received, in order.
func callsOf(f *fakeLoxiLB) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

// deletesOf - the paths of the DELETEs a fake has received, in order.
func deletesOf(f *fakeLoxiLB) []string {
	var paths []string
	for _, c := range callsOf(f) {
		if c.method == http.MethodDelete {
			paths = append(paths, c.path)
		}
	}
	return paths
}

// ruleHost - the host of a stored rule, "" for one without.
func ruleHost(rule map[string]any) string {
	host, _ := rule["host"].(string)
	return host
}

// upgraded - the same gateway, on a build that lists features: a new client,
// as the peer gets when it comes back.
func upgraded(t *testing.T, f *fakeLoxiLB, features ...string) *api.LoxiClient {
	t.Helper()
	f.mu.Lock()
	f.features = features
	f.mu.Unlock()
	return f.client(t)
}

// undetected - a client of f that has not asked it what it is.
func undetected(f *fakeLoxiLB, t *testing.T) *api.LoxiClient {
	t.Helper()
	base, err := url.Parse(f.srv.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	restClient, err := api.NewRESTClient(base, "netlox", "v1", f.srv.Client())
	if err != nil {
		t.Fatalf("NewRESTClient: %v", err)
	}
	return &api.LoxiClient{RestClient: restClient, Url: f.srv.URL, Host: base.Host}
}

// A Service with inference settings is programmed without a host, so that its
// rule takes a request whatever Host it carries.
func TestAnInferenceServiceIsSentWithoutAHost(t *testing.T) {
	gw := gatewayPeer(t, hostlessPeerFeature)
	peer := gw.client(t)
	peer.IsAlive = true
	m, svc := addHarness(t, peer)
	svc.Annotations = map[string]string{lbModeAnnotation: "fullproxy", modelNameAnnotation: "qwen3-32b"}
	if _, err := m.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update service: %v", err)
	}

	if err := m.addLoadBalancer(svc); err != nil {
		t.Fatalf("addLoadBalancer: %v", err)
	}
	rule := gw.storedRule(t)
	if rule == nil {
		t.Fatal("the gateway has no rule")
	}
	if _, has := rule["host"]; has {
		t.Errorf("the rule has host %q, want none", rule["host"])
	}
	if rule["path_prefix"] != "/" || rule["path_match_mode"] != "prefix" {
		t.Errorf("path_prefix %v, path_match_mode %v; want / and prefix", rule["path_prefix"], rule["path_match_mode"])
	}
}

// With appended endpoints the rule is shared with other clusters, which hold
// it under its external IP: it keeps that key, and nothing is removed.
func TestAnInferenceServiceKeepsItsExternalIPWithAppendedEndpoints(t *testing.T) {
	gw := gatewayPeer(t, hostlessPeerFeature)
	peer := gw.client(t)
	peer.IsAlive = true
	m, svc := addHarness(t, peer)
	m.networkConfig.AppendEPs = true
	svc.Annotations = map[string]string{lbModeAnnotation: "fullproxy", modelNameAnnotation: "qwen3-32b"}
	if _, err := m.kubeClient.CoreV1().Services(svc.Namespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update service: %v", err)
	}

	if err := m.addLoadBalancer(svc); err != nil {
		t.Fatalf("addLoadBalancer: %v", err)
	}
	if body := gw.lastBody(t); !strings.Contains(body, `"host":"192.168.0.13"`) {
		t.Errorf("the rule was sent without its external IP as the host\n%s", body)
	}
	if d := deletesOf(gw); len(d) != 0 {
		t.Errorf("DELETEs %v, want none", d)
	}
}

// A peer that finds a rule without a host for any Host gets the rule so,
// under the id of that key, and is cleared of the rule under the other key.
func TestInstallLBSendsAnInferenceRuleWithoutAHost(t *testing.T) {
	gw := gatewayPeer(t, hostlessPeerFeature)
	m := &Manager{}
	lb := inferenceModel()

	if err := m.installLB(gw.client(t), lb, false); err != nil {
		t.Fatalf("installLB: %v", err)
	}
	rule := gw.storedRule(t)
	if rule == nil {
		t.Fatal("the gateway has no rule")
	}
	if _, has := rule["host"]; has {
		t.Errorf("the rule has host %q, want none", rule["host"])
	}
	if want := api.RuleID(&lb.Service); rule["id"] != want {
		t.Errorf("id %v, want %s, the id of the key without a host", rule["id"], want)
	}
	if posts, _, readBacks := gw.counts(); posts != 1 || readBacks != 1 {
		t.Errorf("posts %d, read-backs %d; want 1, 1", posts, readBacks)
	}
}

// A gateway that does not list the feature matches a rule without a host
// against no request, so it keeps getting the rule under its external IP.
func TestInstallLBKeysAnInferenceRuleByItsExternalIPOnAnOlderGateway(t *testing.T) {
	gw := gatewayPeer(t)
	m := &Manager{}
	lb := inferenceModel()

	if err := m.installLB(gw.client(t), lb, false); err != nil {
		t.Fatalf("installLB: %v", err)
	}
	rule := gw.storedRule(t)
	if rule == nil {
		t.Fatal("the gateway has no rule")
	}
	if ruleHost(rule) != "10.0.0.1" {
		t.Errorf("host %q, want the external IP 10.0.0.1", ruleHost(rule))
	}
	legacy := underItsExternalIP(lb)
	if want := api.RuleID(&legacy.Service); rule["id"] != want {
		t.Errorf("id %v, want %s, the id of the key with the external IP", rule["id"], want)
	}
	if lb.Service.Host != "" {
		t.Errorf("installLB set host %q on the caller's model", lb.Service.Host)
	}
}

// After an upgrade the gateway still holds the rule under its external IP,
// and finds it first for a request to that address: left there, it would go
// on serving them from endpoints nobody updates. It goes once the rule
// without a host is in, so that no request is left without a rule between.
func TestInstallLBRemovesTheRuleUnderItsExternalIP(t *testing.T) {
	gw := gatewayPeer(t)
	m := &Manager{}
	lb := inferenceModel()

	if err := m.installLB(gw.client(t), lb, false); err != nil {
		t.Fatalf("installLB on the older gateway: %v", err)
	}
	if rule := gw.storedRule(t); ruleHost(rule) != "10.0.0.1" {
		t.Fatalf("the older gateway holds the rule with host %q, want 10.0.0.1", ruleHost(rule))
	}
	before := len(callsOf(gw))

	if err := m.installLB(upgraded(t, gw, hostlessPeerFeature), lb, false); err != nil {
		t.Fatalf("installLB after the upgrade: %v", err)
	}
	rule := gw.storedRule(t) // fails on more than one
	if rule == nil {
		t.Fatal("the gateway has no rule")
	}
	if _, has := rule["host"]; has {
		t.Errorf("the rule left has host %q, want the one without a host", rule["host"])
	}

	calls := callsOf(gw)[before:]
	if len(calls) != 2 || calls[0].method != http.MethodPost || calls[1].method != http.MethodDelete {
		t.Fatalf("calls %+v, want the POST and then one DELETE", calls)
	}
	del := calls[1]
	if del.path != externalIPRuleDelete {
		t.Errorf("DELETE %s, want %s", del.path, externalIPRuleDelete)
	}
	if del.query.Get("path_prefix") != "/" || del.query.Get("path_match_mode") != "prefix" ||
		del.query.Get("model_name") != "qwen3-32b" {
		t.Errorf("DELETE query %v, want path_prefix=/, path_match_mode=prefix and the model", del.query)
	}
}

// The other way round: a gateway replaced by a build without the feature
// gets the rule under its external IP, and loses the one without a host.
func TestInstallLBRemovesTheRuleWithoutAHostFromAnOlderGateway(t *testing.T) {
	gw := gatewayPeer(t, hostlessPeerFeature)
	m := &Manager{}
	lb := inferenceModel()

	if err := m.installLB(gw.client(t), lb, false); err != nil {
		t.Fatalf("installLB: %v", err)
	}
	if err := m.installLB(upgraded(t, gw), lb, false); err != nil {
		t.Fatalf("installLB on the build without the feature: %v", err)
	}
	rule := gw.storedRule(t)
	if ruleHost(rule) != "10.0.0.1" {
		t.Errorf("the rule left has host %q, want 10.0.0.1", ruleHost(rule))
	}
	if d := deletesOf(gw); len(d) == 0 || d[len(d)-1] != inferenceRuleDelete {
		t.Errorf("DELETEs %v, want the last to name the rule without a host", d)
	}
}

// The rule under the other key is usually not there, and the gateway answers
// 404: that is what the removal asks for. Any other failure leaves the peer
// to be tried again, not held: nothing about the rule is wrong.
func TestInstallLBSettlesTheRemovalOfTheOtherKey(t *testing.T) {
	lb := inferenceModel()

	gone := gatewayPeer(t, hostlessPeerFeature)
	gone.deleteStatus, gone.deleteResult = http.StatusNotFound, "no-rule error"
	if err := (&Manager{}).installLB(gone.client(t), lb, false); err != nil {
		t.Errorf("installLB with no rule under the other key = %v, want nil", err)
	}

	failing := gatewayPeer(t, hostlessPeerFeature)
	failing.deleteStatus, failing.deleteResult = http.StatusInternalServerError, "busy"
	err := (&Manager{}).installLB(failing.client(t), lb, false)
	if err == nil {
		t.Fatal("installLB = nil while the rule under the other key could not be removed")
	}
	if st := peerStateOf(err); st.phase != peerPending {
		t.Errorf("the peer is %v after %v, want it pending", st.phase, err)
	}
}

// A rule already there answers 409, and may have been left with the other
// key beside it by an attempt whose removal failed: it is removed then too.
func TestInstallLBRemovesTheOtherKeyOfARuleAlreadyThere(t *testing.T) {
	gw := gatewayPeer(t)
	m := &Manager{}
	lb := inferenceModel()
	if err := m.installLB(gw.client(t), lb, false); err != nil {
		t.Fatalf("installLB on the older gateway: %v", err)
	}
	peer := upgraded(t, gw, hostlessPeerFeature)

	gw.mu.Lock()
	gw.deleteStatus, gw.deleteResult = http.StatusInternalServerError, "busy"
	gw.mu.Unlock()
	if err := m.installLB(peer, lb, false); err == nil {
		t.Fatal("installLB = nil while the removal failed")
	}

	gw.mu.Lock()
	gw.deleteStatus, gw.deleteResult = 0, ""
	gw.createAnswers = []fakeAnswer{{status: http.StatusConflict, result: "lbrule-exists error"}}
	gw.mu.Unlock()
	if err := m.installLB(peer, lb, false); err != nil {
		t.Fatalf("installLB of the rule already there: %v", err)
	}
	if rule := gw.storedRule(t); rule == nil || ruleHost(rule) != "" {
		t.Errorf("the gateway is left with %v, want the rule without a host alone", rule)
	}
}

// Which key a gateway holds the rule under is not kept: its build may have
// changed since the install, and an install may have failed before it cleared
// the other. A delete names both.
func TestDeleteLBRemovesAnInferenceRuleUnderEitherKey(t *testing.T) {
	lb := inferenceModel()
	for name, features := range map[string][]string{
		"under its external IP": nil,
		"without a host":        {hostlessPeerFeature},
	} {
		t.Run(name, func(t *testing.T) {
			gw := gatewayPeer(t, features...)
			peer := gw.client(t)
			m := &Manager{networkConfig: &config.NetworkConfig{}}
			if err := m.installLB(peer, lb, false); err != nil {
				t.Fatalf("installLB: %v", err)
			}
			if gw.storedRule(t) == nil {
				t.Fatal("the gateway has no rule")
			}
			before := len(deletesOf(gw))

			if err := m.deleteLB(peer, lb); err != nil {
				t.Fatalf("deleteLB: %v", err)
			}
			if rule := gw.storedRule(t); rule != nil {
				t.Errorf("the gateway still has %v", rule)
			}
			sent := deletesOf(gw)[before:]
			if len(sent) != 2 || !slices.Contains(sent, inferenceRuleDelete) || !slices.Contains(sent, externalIPRuleDelete) {
				t.Errorf("DELETEs %v, want one for each key", sent)
			}
		})
	}
}

// Neither key there is a rule gone; a failure on either is a failure.
func TestDeleteLBReadsEachKeysAnswer(t *testing.T) {
	lb := inferenceModel()
	m := &Manager{networkConfig: &config.NetworkConfig{}}

	gone := gatewayPeer(t)
	gone.deleteStatus, gone.deleteResult = http.StatusNotFound, "no-rule error"
	if err := m.deleteLB(gone.client(t), lb); err != nil {
		t.Errorf("deleteLB with neither key there = %v, want nil", err)
	}
	if n := len(deletesOf(gone)); n != 2 {
		t.Errorf("%d DELETEs, want 2", n)
	}

	failing := gatewayPeer(t)
	failing.deleteStatus, failing.deleteResult = http.StatusInternalServerError, "busy"
	if err := m.deleteLB(failing.client(t), lb); err == nil {
		t.Error("deleteLB = nil while the gateway failed the deletes")
	}
}

// Plain loxilb refuses an inference rule, so it holds neither key. It reads
// a delete without a host as one of whatever rule has the address and port,
// leaving the path aside - and that may be another Service's, such as the
// Gateway's own on a listener a pool has given back. It is named the rule
// under its external IP alone, as it always was.
func TestDeleteLBNamesNoRuleWithoutAHostOnPlainLoxilb(t *testing.T) {
	lb := inferenceModel()
	for name, peerOf := range map[string]func(*fakeLoxiLB, *testing.T) *api.LoxiClient{
		"plain loxilb":                    (*fakeLoxiLB).client,
		"a peer not yet known for a kind": undetected,
	} {
		t.Run(name, func(t *testing.T) {
			plain := newFakeLoxiLB(t, "")
			peer := peerOf(plain, t)
			m := deleteManager(peer)
			m.lbCache[GenKey("llm", "vllm")].LbServicePairs["pair"].LbModelList = []api.LoadBalancerModel{lb}

			if err := m.deleteLB(peer, lb); err != nil {
				t.Fatalf("deleteLB: %v", err)
			}
			m.DeleteAllLoadBalancer()
			sent := deletesOf(plain)
			if len(sent) != 2 || sent[0] != externalIPRuleDelete || sent[1] != externalIPRuleDelete {
				t.Errorf("DELETEs %v, want the rule under its external IP, once for each delete", sent)
			}
		})
	}
}

// With appended endpoints a delete is one detach of the rule as it was sent.
func TestDeleteLBDetachesAnInferenceRuleOnce(t *testing.T) {
	gw := gatewayPeer(t, hostlessPeerFeature)
	m := &Manager{networkConfig: &config.NetworkConfig{AppendEPs: true}}
	lb := underItsExternalIP(inferenceModel())

	if err := m.deleteLB(gw.client(t), lb); err != nil {
		t.Fatalf("deleteLB: %v", err)
	}
	if posts, deletes, _ := gw.counts(); posts != 1 || deletes != 0 {
		t.Errorf("posts %d, deletes %d; want the one detach", posts, deletes)
	}
	if body := gw.lastBody(t); !strings.Contains(body, `"host":"10.0.0.1"`) {
		t.Errorf("the detach does not name the rule by its external IP\n%s", body)
	}
}

// DeleteAllLoadBalancer removes an inference rule under either key as well.
func TestDeleteAllLoadBalancerRemovesAnInferenceRuleUnderEitherKey(t *testing.T) {
	gw := gatewayPeer(t)
	peer := gw.client(t)
	lb := inferenceModel()
	m := deleteManager(peer)
	m.lbCache[GenKey("llm", "vllm")].LbServicePairs["pair"].LbModelList = []api.LoadBalancerModel{lb}

	if err := m.installLB(peer, lb, false); err != nil {
		t.Fatalf("installLB: %v", err)
	}
	if rule := gw.storedRule(t); ruleHost(rule) != "10.0.0.1" {
		t.Fatalf("the gateway holds the rule with host %q, want 10.0.0.1", ruleHost(rule))
	}
	m.DeleteAllLoadBalancer()
	if rule := gw.storedRule(t); rule != nil {
		t.Errorf("the gateway still has %v", rule)
	}
}

// A gateway route's key is its route's, and an ordinary service has none:
// neither is given another, and neither has a second key to remove.
func TestOtherRulesKeepTheirKey(t *testing.T) {
	plain := plainModel()
	plain.Endpoints = []api.LoadBalancerEndpoint{{EndpointIP: "10.1.0.1", TargetPort: 8000, Weight: 1}}
	for name, lb := range map[string]api.LoadBalancerModel{
		"a gateway route without a host": routeWithoutAHost(),
		"an ordinary service":            plain,
	} {
		t.Run(name, func(t *testing.T) {
			for _, features := range [][]string{nil, {hostlessPeerFeature}} {
				gw := gatewayPeer(t, features...)
				peer := gw.client(t)
				m := &Manager{networkConfig: &config.NetworkConfig{}}

				if err := m.installLB(peer, lb, false); err != nil {
					t.Fatalf("installLB: %v", err)
				}
				if rule := gw.storedRule(t); rule == nil || ruleHost(rule) != "" {
					t.Errorf("stored %v, want the rule without a host", rule)
				}
				if d := deletesOf(gw); len(d) != 0 {
					t.Errorf("DELETEs after the install: %v, want none", d)
				}
				if err := m.deleteLB(peer, lb); err != nil {
					t.Fatalf("deleteLB: %v", err)
				}
				if d := deletesOf(gw); len(d) != 1 {
					t.Errorf("DELETEs for its delete: %v, want one", d)
				}
			}
		})
	}
}
