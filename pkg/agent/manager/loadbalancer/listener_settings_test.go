package loadbalancer

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/loxilb-io/kube-loxilb/pkg/api"
)

// with - svc with one more annotation.
func with(svc *corev1.Service, key, value string) *corev1.Service {
	svc.Annotations[key] = value
	return svc
}

// The connection settings of the oldest Service on a listener hold it: a
// Service declaring others yields, whichever of the four it is.
func TestOlderConnectionSettingsHoldTheListener(t *testing.T) {
	for _, key := range []string{connectionLimitAnnotation, timeoutMemberConnectAnnotation,
		timeoutMemberDataAnnotation, timeoutTCPInspectAnnotation} {
		a := with(onListener("a", 0, "", ""), key, "100")
		b := onListener("b", 1, "", "")
		m, _ := listenerManager(t, a, b)

		if v := m.judgeListeners(b); v.yieldTo == nil || v.yieldTo.Name != "a" || v.reason != ReasonListenerSettingConflict {
			t.Errorf("%s: b yields to %v (%s), want a for %s", key, v.yieldTo, v.reason, ReasonListenerSettingConflict)
		}
		if v := m.judgeListeners(a); v.yieldTo != nil || names(v.outranks) != "b" {
			t.Errorf("%s: a: yieldTo %v, outranks %q; want nil and b", key, v.yieldTo, names(v.outranks))
		}
	}
}

func TestSameConnectionSettingsShareTheListener(t *testing.T) {
	a := with(with(onListener("a", 0, "", ""), connectionLimitAnnotation, "100"), timeoutMemberDataAnnotation, "30000")
	b := with(with(onListener("b", 1, "", ""), connectionLimitAnnotation, "100"), timeoutMemberDataAnnotation, "30000")
	m, _ := listenerManager(t, a, b)

	if v := m.judgeListeners(b); v.yieldTo != nil {
		t.Errorf("b yields to %s although they agree", v.yieldTo.Name)
	}
	if v := m.judgeListeners(a); len(v.outranks) != 0 {
		t.Errorf("a outranks %q although they agree", names(v.outranks))
	}
}

// As the gateway compares them: by the value sent, so an annotation left out
// and one of 0 agree, and a timeoutTcpInspect of 0 is its default of 10000.
func TestConnectionSettingsAreComparedAsTheGatewayDoes(t *testing.T) {
	cases := []struct {
		key, a, b string
		agree     bool
	}{
		{connectionLimitAnnotation, "", "0", true},
		{timeoutTCPInspectAnnotation, "", "10000", true},
		{timeoutTCPInspectAnnotation, "0", "10000", true},
		{timeoutTCPInspectAnnotation, "", "5000", false},
		{timeoutMemberConnectAnnotation, "", "10000", false},
	}
	for _, c := range cases {
		a, b := onListener("a", 0, "", ""), onListener("b", 1, "", "")
		if c.a != "" {
			with(a, c.key, c.a)
		}
		with(b, c.key, c.b)
		m, _ := listenerManager(t, a, b)

		if yields := m.judgeListeners(b).yieldTo != nil; yields == c.agree {
			t.Errorf("%s %q and %q: yields %v, want agree %v", c.key, c.a, c.b, yields, c.agree)
		}
	}
}

// A Service that agrees with the oldest stays, even next to one that does not.
func TestTheConnectionSettingsOfTheOldestDecide(t *testing.T) {
	a := with(onListener("a", 0, "", ""), connectionLimitAnnotation, "100")
	b := onListener("b", 1, "", "")
	c := with(onListener("c", 2, "", ""), connectionLimitAnnotation, "100")
	m, _ := listenerManager(t, a, b, c)

	if v := m.judgeListeners(b); v.yieldTo == nil || v.yieldTo.Name != "a" {
		t.Errorf("b yields to %v, want a", v.yieldTo)
	}
	if v := m.judgeListeners(c); v.yieldTo != nil {
		t.Errorf("c yields to %s although it agrees with the oldest", v.yieldTo.Name)
	}
	if v := m.judgeListeners(a); names(v.outranks) != "b" {
		t.Errorf("a outranks %q, want b", names(v.outranks))
	}
}

// The gateway compares the connection settings of fullproxy rules only.
func TestOnlyFullProxyRulesShareConnectionSettings(t *testing.T) {
	a := with(onListener("a", 0, "", ""), connectionLimitAnnotation, "100")
	a.Annotations[lbModeAnnotation] = "default"
	b := onListener("b", 1, "", "")
	m, _ := listenerManager(t, a, b)

	if v := m.judgeListeners(b); v.yieldTo != nil {
		t.Error("b yields to a rule that is not fullproxy")
	}
}

// A Service whose gateway annotations do not parse is not programmed, so it
// holds no listener to its settings: the oldest one that can be read does.
func TestUnreadableConnectionSettingsHoldNoListener(t *testing.T) {
	a := with(onListener("a", 0, "", ""), connectionLimitAnnotation, "many")
	b := with(onListener("b", 1, "", ""), connectionLimitAnnotation, "100")
	c := onListener("c", 2, "", "")
	m, _ := listenerManager(t, a, b, c)

	if v := m.judgeListeners(b); v.yieldTo != nil {
		t.Errorf("b yields to %s, whose settings cannot be read", v.yieldTo.Name)
	}
	if v := m.judgeListeners(c); v.yieldTo == nil || v.yieldTo.Name != "b" {
		t.Errorf("c yields to %v, want b: the oldest whose settings can be read", v.yieldTo)
	}
	if v := m.judgeListeners(a); v.yieldTo != nil || len(v.outranks) != 0 {
		t.Errorf("a: yieldTo %v, outranks %q; want neither", v.yieldTo, names(v.outranks))
	}
}

// At odds with the same older Service on both, a Service is told of the
// credential policy.
func TestThePolicyIsToldBeforeTheConnectionSettings(t *testing.T) {
	a := with(onListener("a", 0, api.APIKeyAuthJWT, "kc"), connectionLimitAnnotation, "100")
	b := onListener("b", 1, "", "")
	m, _ := listenerManager(t, a, b)

	for i := 0; i < 20; i++ { // the listeners are walked in map order
		if v := m.judgeListeners(b); v.reason != ReasonListenerAuthConflict {
			t.Fatalf("b yields for %s, want %s", v.reason, ReasonListenerAuthConflict)
		}
	}
}

// A Service that yields says which annotation is apart, with both values, and
// names the older Service.
func TestSettingConflictIsReported(t *testing.T) {
	a := with(with(onListener("a", 0, "", ""), connectionLimitAnnotation, "100"), timeoutMemberDataAnnotation, "30000")
	b := with(onListener("b", 1, "", ""), connectionLimitAnnotation, "200")
	m, recorder := listenerManager(t, a, b)

	for i := 0; i < 2; i++ {
		if yields, err := m.settleListeners(b, GenKey("llm", "b")); !yields || err != nil {
			t.Fatalf("settleListeners = %v, %v; want it to yield", yields, err)
		}
	}
	if len(recorder.events) != 1 || recorder.events[0].reason != ReasonListenerSettingConflict {
		t.Fatalf("events = %+v, want one %s", recorder.events, ReasonListenerSettingConflict)
	}
	for _, want := range []string{"llm/a", "192.168.0.13:8080/tcp",
		"loxilb.io/connection-limit (100 there, 200 here)", "loxilb.io/timeout-member-data (30000 there, unset here)"} {
		if !strings.Contains(recorder.events[0].message, want) {
			t.Errorf("event %q does not say %q", recorder.events[0].message, want)
		}
	}
	if strings.Contains(recorder.events[0].message, timeoutTCPInspectAnnotation) {
		t.Errorf("event %q names an annotation the two agree on", recorder.events[0].message)
	}
}

// What a Service yields over can change while the Service it yields to stays:
// it is told again then, and not left with the event about what it has fixed.
func TestAYieldingServiceIsToldWhenTheConflictChanges(t *testing.T) {
	a := with(onListener("a", 0, api.APIKeyAuthJWT, "kc"), connectionLimitAnnotation, "100")
	m, recorder := listenerManager(t, a, onListener("b", 1, "", ""))
	reasons := func() string {
		var out []string
		for _, e := range recorder.events {
			out = append(out, e.reason)
		}
		return strings.Join(out, ",")
	}

	m.settleListeners(onListener("b", 1, "", ""), GenKey("llm", "b"))
	if got := reasons(); got != ReasonListenerAuthConflict {
		t.Fatalf("events %q, want %s", got, ReasonListenerAuthConflict)
	}

	// b takes a's policy, and still declares no connection limit.
	agreed := onListener("b", 1, api.APIKeyAuthJWT, "kc")
	for i := 0; i < 2; i++ {
		if yields, _ := m.settleListeners(agreed, GenKey("llm", "b")); !yields {
			t.Fatal("b no longer yields although its connection limit is another")
		}
	}
	if got := reasons(); got != ReasonListenerAuthConflict+","+ReasonListenerSettingConflict {
		t.Fatalf("events %q, want the connection settings reported once after the policy", got)
	}

	// Another value, still apart: said again, with the new value.
	other := with(onListener("b", 1, api.APIKeyAuthJWT, "kc"), connectionLimitAnnotation, "50")
	m.settleListeners(other, GenKey("llm", "b"))
	if n := len(recorder.events); n != 3 || !strings.Contains(recorder.events[2].message, "50 here") {
		t.Errorf("events = %+v, want a third naming the new value", recorder.events)
	}

	if yields, _ := m.settleListeners(with(onListener("b", 1, api.APIKeyAuthJWT, "kc"), connectionLimitAnnotation, "100"),
		GenKey("llm", "b")); yields {
		t.Error("b yields although it agrees with a")
	}
	if len(m.yielding) != 0 || len(m.yieldingOver) != 0 {
		t.Errorf("left after b agreed: yielding %v, over %v", m.yielding, m.yieldingOver)
	}
}

// What a rule in the cache holds its listener to is read from the rule as it
// was sent.
func TestARuleHoldsItsListenerToItsConnectionSettings(t *testing.T) {
	rule := func(limit, inspect uint32) api.LoadBalancerModel {
		lb := api.LoadBalancerModel{Service: api.LoadBalancerService{Mode: api.LBModeFullProxy}}
		lb.Service.ConnectionLimit, lb.Service.TimeoutTCPInspect = limit, inspect
		return lb
	}
	l4 := rule(100, 0)
	l4.Service.Mode = api.LBModeDefault

	cases := []struct {
		name  string
		other api.LoadBalancerModel
		want  bool
	}{
		{"another connection limit", rule(100, 0), true},
		{"the same settings", rule(0, 0), false},
		{"timeoutTcpInspect at its default, written out", rule(0, defaultTimeoutTCPInspect), false},
		{"another timeoutTcpInspect", rule(0, 5000), true},
		{"a rule that is not fullproxy", l4, false},
	}
	for _, c := range cases {
		if got := holdsListenerOtherwise([]api.LoadBalancerModel{c.other}, rule(0, 0)); got != c.want {
			t.Errorf("%s: holds the listener otherwise = %v, want %v", c.name, got, c.want)
		}
	}
}
