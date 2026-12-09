/*
 * Copyright (c) 2026 NetLOX Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at:
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package gatewayapi

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// A Gateway's ingress service is the L4 rule in front of loxilb-ingress, and
// the load-balancer manager makes that rule from the Service's loxilb.io/
// annotations and its externalTrafficPolicy. Both are the Gateway's to say:
// its annotations are the Service's, and one of them names the policy. They
// are kept so for as long as the Service is there. A Gateway annotated after
// its ingress service was made, with loxilb.io/useproxyprotov2 say, used to
// keep the rule it had.
//
// So what is changed on the Service itself does not stay, and the Service
// says why: two labels name what it belongs to, and each time it is written
// to match its Gateway an event on it says what was changed and where to
// change it.

const (
	// externalTrafficPolicyAnnotation - on a Gateway, the
	// externalTrafficPolicy of its ingress service: Cluster, which it is
	// without the annotation, or Local. A Gateway has no field for it.
	//
	// With Local a node's kube-proxy hands a connection to the loxilb-ingress
	// pods of that node alone and leaves its source address as it came: the
	// client's, or with loxilb.io/lbmode onearm or fullnat that of the loxilb
	// in front. loxilb-ingress can then tell the connections that came
	// through that loxilb from the ones that did not.
	externalTrafficPolicyAnnotation = "loxilb.io/external-traffic-policy"

	// reasonInvalidTrafficPolicy - the event on a Gateway whose
	// externalTrafficPolicyAnnotation is neither policy.
	reasonInvalidTrafficPolicy = "InvalidExternalTrafficPolicy"

	// gatewayNameLabel - on an ingress service, the name of its Gateway: the
	// label the Gateway API asks of what an implementation makes for a
	// Gateway (GEP-1762). managedByLabel - Kubernetes' label for what
	// manages an object. kubectl describe shows a Service's labels, and not
	// its owner.
	gatewayNameLabel = "gateway.networking.k8s.io/gateway-name"
	managedByLabel   = "app.kubernetes.io/managed-by"

	// reasonSetFromGateway - the event on an ingress service that was
	// written to match its Gateway.
	reasonSetFromGateway = "SetFromGateway"

	// mostChangesSaid - how many changes a reasonSetFromGateway event
	// names; the rest are counted.
	mostChangesSaid = 8
)

// ingressServiceTrafficPolicy - the externalTrafficPolicy a Gateway asks of
// its ingress service, in any case of letters, and what it wrote when that is
// neither policy: it then has Cluster, as without the annotation.
func ingressServiceTrafficPolicy(gateway *v1.Gateway) (policy corev1.ServiceExternalTrafficPolicy, invalid string) {
	value := strings.TrimSpace(gateway.Annotations[externalTrafficPolicyAnnotation])
	switch {
	case value == "", strings.EqualFold(value, string(corev1.ServiceExternalTrafficPolicyTypeCluster)):
		return corev1.ServiceExternalTrafficPolicyTypeCluster, ""
	case strings.EqualFold(value, string(corev1.ServiceExternalTrafficPolicyTypeLocal)):
		return corev1.ServiceExternalTrafficPolicyTypeLocal, ""
	}
	return corev1.ServiceExternalTrafficPolicyTypeCluster, value
}

// trafficPolicyOf - a Service's externalTrafficPolicy; Cluster when unset, as
// the API server sets it.
func trafficPolicyOf(svc *corev1.Service) corev1.ServiceExternalTrafficPolicy {
	if svc.Spec.ExternalTrafficPolicy == "" {
		return corev1.ServiceExternalTrafficPolicyTypeCluster
	}
	return svc.Spec.ExternalTrafficPolicy
}

// ingressServiceAnnotations - the annotations a Gateway's ingress service
// should have, given the ones it has; have is nil for one not made yet.
//
// A new one starts with all of the Gateway's, as it always has. After that
// the loxilb.io/ ones are kept the Gateway's: one the Service has and the
// Gateway does not is one the Gateway had before, or one put on the Service
// by hand, and goes, as the rule is made from the Service's and would keep
// what the Gateway no longer asks for. What else the Service has stays as it
// is: others may note things on it, and the Gateway's other annotations -
// kubectl's copy of what was applied, for one - are not a reason to write the
// Service again.
func (gm *GatewayManager) ingressServiceAnnotations(gateway *v1.Gateway, have map[string]string) map[string]string {
	annotations := make(map[string]string, len(have)+len(gateway.Annotations)+3)
	if have == nil {
		maps.Copy(annotations, gateway.Annotations)
	} else {
		for k, v := range have {
			if !strings.HasPrefix(k, loxilbAnnotationPrefix) {
				annotations[k] = v
			}
		}
		copyLoxilbAnnotations(gateway.Annotations, annotations)
	}

	annotations["gateway-api-controller"] = gm.networkConfig.LoxilbGatewayClass
	annotations["parent-gateway"] = gateway.Name
	annotations["ipam-address"] = gateway.Spec.Addresses[0].Value
	return annotations
}

// ingressServiceLabels - the labels a Gateway's ingress service should have,
// given the ones it has; have is nil for one not made yet. The two that say
// whose it is are kept on it, and its other labels stay as they are.
func ingressServiceLabels(gateway *v1.Gateway, have map[string]string) map[string]string {
	labels := make(map[string]string, len(have)+3)
	if have == nil {
		labels["implementation"] = implementation
	} else {
		maps.Copy(labels, have)
	}
	labels[gatewayNameLabel] = gateway.Name
	labels[managedByLabel] = implementation
	return labels
}

// ingressServiceAsAsked - a Gateway's ingress service as the Gateway asks
// for it: existing with the ports of the Gateway's listeners, its
// annotations, its policy and its labels, without a selector and controlled
// by the Gateway. differs - whether that is not existing, which is written
// only then. said - what of it the event on the Service names: the
// annotations, the policy and the labels, which are set on the Gateway. The
// ports are not among them: with direct routes they come and go with the
// routes, and that is logged.
//
// Only what differs is set: the node ports the API server gave stay where
// the ports do.
func (gm *GatewayManager) ingressServiceAsAsked(gateway *v1.Gateway, existing *corev1.Service,
	ports []corev1.ServicePort, policy corev1.ServiceExternalTrafficPolicy) (asked *corev1.Service, differs bool, said []string) {
	asked = existing.DeepCopy()

	if annotations := gm.ingressServiceAnnotations(gateway, existing.Annotations); !maps.Equal(existing.Annotations, annotations) {
		asked.Annotations = annotations
		said = append(said, mapChanges("annotation", existing.Annotations, annotations)...)
	}
	// An unset policy is Cluster.
	if trafficPolicyOf(existing) != policy {
		asked.Spec.ExternalTrafficPolicy = policy
		said = append(said, fmt.Sprintf("externalTrafficPolicy set to %s", policy))
	}
	if labels := ingressServiceLabels(gateway, existing.Labels); !maps.Equal(existing.Labels, labels) {
		asked.Labels = labels
		said = append(said, mapChanges("label", existing.Labels, labels)...)
	}
	differs = len(said) > 0

	if !servicePortsEqual(existing.Spec.Ports, ports) {
		asked.Spec.Ports = ports
		differs = true
	}
	// Its endpoints are written by this manager (ingress_endpoints.go).
	if len(existing.Spec.Selector) != 0 {
		asked.Spec.Selector = nil
		differs = true
	}
	if !controlledBy(existing, gateway) {
		asked.OwnerReferences = gatewayControllerRef(gateway)
		differs = true
	}
	return asked, differs, said
}

// mapChanges - what turns have into want, a key at a time in the order of
// the keys: "<kind> <key> set" for one added or changed, "<kind> <key>
// removed" for one that goes. The values are left out: they can be long.
func mapChanges(kind string, have, want map[string]string) []string {
	var changes []string
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if v, ok := have[k]; !ok || v != want[k] {
			changes = append(changes, fmt.Sprintf("%s %s set", kind, k))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(have)) {
		if _, ok := want[k]; !ok {
			changes = append(changes, fmt.Sprintf("%s %s removed", kind, k))
		}
	}
	return changes
}

// recordSetFromGateway - say on an ingress service what was changed on it to
// match its Gateway, and that it is the Gateway where those are set: what
// was put on the Service by hand is gone by then, and this is where the one
// who put it there finds out why.
func (gm *GatewayManager) recordSetFromGateway(svc *corev1.Service, gateway *v1.Gateway, changes []string) {
	if gm.eventRecorder == nil || len(changes) == 0 {
		return
	}
	if more := len(changes) - mostChangesSaid; more > 0 {
		changes = append(slices.Clone(changes[:mostChangesSaid]), fmt.Sprintf("and %d more", more))
	}
	gm.eventRecorder.Eventf(svc, corev1.EventTypeNormal, reasonSetFromGateway,
		"%s: Gateway %s/%s sets this Service's loxilb.io/ annotations and externalTrafficPolicy. "+
			"Change them on the Gateway; the policy is its %s annotation",
		strings.Join(changes, ", "), gateway.Namespace, gateway.Name, externalTrafficPolicyAnnotation)
}

// warnInvalidTrafficPolicy - say on the Gateway that its
// externalTrafficPolicyAnnotation is not a policy, when it is not.
func (gm *GatewayManager) warnInvalidTrafficPolicy(gateway *v1.Gateway) {
	if _, invalid := ingressServiceTrafficPolicy(gateway); invalid != "" {
		gm.recordGatewayWarning(gateway, reasonInvalidTrafficPolicy,
			fmt.Sprintf("%s is %q, which is neither Cluster nor Local: the ingress service has Cluster", externalTrafficPolicyAnnotation, invalid))
	}
}
