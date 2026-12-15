package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// forwarded_for sits flat in serviceArguments, goes out only when set, and is
// read back as the gateway gives it: true when on, absent when off.
func TestForwardedForWireField(t *testing.T) {
	on := mustMarshal(t, &LoadBalancerModel{Service: LoadBalancerService{ExternalIP: "10.0.0.1", Port: 443, ForwardedFor: true}})
	if !strings.Contains(on, `"forwarded_for":true`) {
		t.Errorf("payload missing forwarded_for\n%s", on)
	}

	off := mustMarshal(t, &LoadBalancerModel{Service: LoadBalancerService{ExternalIP: "10.0.0.1", Port: 443}})
	if strings.Contains(off, "forwarded_for") {
		t.Errorf("forwarded_for went out unset\n%s", off)
	}

	for body, want := range map[string]bool{
		`{"serviceArguments":{"externalIP":"10.0.0.1","port":443,"forwarded_for":true}}`: true,
		`{"serviceArguments":{"externalIP":"10.0.0.1","port":443}}`:                      false,
	} {
		var model LoadBalancerModel
		if err := json.Unmarshal([]byte(body), &model); err != nil {
			t.Fatal(err)
		}
		if model.Service.ForwardedFor != want {
			t.Errorf("ForwardedFor = %v, want %v, read from %s", model.Service.ForwardedFor, want, body)
		}
	}
}

// Plain loxilb does not know the field, so it is taken off a payload bound
// for it, and the model the other peers are sent keeps it.
func TestStripGatewayFieldsTakesForwardedFor(t *testing.T) {
	src := LoadBalancerModel{Service: LoadBalancerService{ExternalIP: "10.0.0.1", Port: 443, ForwardedFor: true}}

	stripped := src
	StripGatewayFields(&stripped)

	if payload := mustMarshal(t, &stripped); strings.Contains(payload, "forwarded_for") {
		t.Errorf("forwarded_for reached a plain loxilb payload\n%s", payload)
	}
	if !src.Service.ForwardedFor {
		t.Error("StripGatewayFields changed the source model")
	}
}
