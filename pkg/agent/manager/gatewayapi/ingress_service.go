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

// warnInvalidTrafficPolicy - say on the Gateway that its
// externalTrafficPolicyAnnotation is not a policy, when it is not.
func (gm *GatewayManager) warnInvalidTrafficPolicy(gateway *v1.Gateway) {
	if _, invalid := ingressServiceTrafficPolicy(gateway); invalid != "" {
		gm.recordGatewayWarning(gateway, reasonInvalidTrafficPolicy,
			fmt.Sprintf("%s is %q, which is neither Cluster nor Local: the ingress service has Cluster", externalTrafficPolicyAnnotation, invalid))
	}
}
