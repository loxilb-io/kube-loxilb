/*
 * Copyright (c) 2022 NetLOX Inc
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
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The gateway under loxilb-ingress can write X-Forwarded-For,
// X-Forwarded-Proto and X-Forwarded-Host itself on every request of an
// Ingress's rules, after removing what the client sent under those names. An
// Ingress asks for it with loxilb.io/forwarded-for: "true".
//
// A route asks with that annotation, which its Ingresses carry as they carry
// its others. A Gateway asks for every route on it with the same annotation:
// their Ingresses are given it, except a route's that has the annotation
// itself, whatever it says there.
//
// Whether loxilb-ingress reads the annotation is told by its pods. Each
// lists what it reads in loxilb.io/ingress-features, names separated by
// commas, as its manifest has them. A build that does not read it passes the
// annotation by without a word, so a Gateway's is written only while no
// loxilb-ingress pod is without forwarded-for in that list, and a route is
// told when what it or its Gateway asks for is not applied.

const (
	// forwardedForAnnotation - on a Gateway, a route or an Ingress.
	forwardedForAnnotation = "loxilb.io/forwarded-for"
	// ingressFeaturesAnnotation - on a loxilb-ingress pod.
	ingressFeaturesAnnotation = "loxilb.io/ingress-features"
	// ingressFeatureForwardedFor - what a pod that reads
	// forwardedForAnnotation lists.
	ingressFeatureForwardedFor = "forwarded-for"

	// directLoadBalanceAnnotationPrefix - the annotations of an Ingress
	// loxilb-ingress serves with L4 rules, which take no forwarded_for.
	directLoadBalanceAnnotationPrefix = "loxilb.io/direct-loadbalance-"
)

// asksForwardedFor - whether annotations ask for it: with "true" and nothing
// else, as loxilb-ingress reads it.
func asksForwardedFor(annotations map[string]string) bool {
	return annotations[forwardedForAnnotation] == "true"
}

// forwardedForAsked - whether it is asked for of a route on gw, and whether
// by the Gateway: the route's own annotation decides where it has one.
func forwardedForAsked(gw *v1.Gateway, route map[string]string) (asked, byGateway bool) {
	if _, own := route[forwardedForAnnotation]; own {
		return asksForwardedFor(route), false
	}
	return asksForwardedFor(gw.Annotations), true
}

// listsIngressFeature - whether a loxilb-ingress pod lists feature.
func listsIngressFeature(pod *corev1.Pod, feature string) bool {
	for _, name := range strings.Split(pod.Annotations[ingressFeaturesAnnotation], ",") {
		if strings.TrimSpace(name) == feature {
			return true
		}
	}
	return false
}

// loxilbIngressPods - the loxilb-ingress pods there are, in every namespace,
// without those on their way out.
func (h *HTTPRouteManager) loxilbIngressPods() []*corev1.Pod {
	if h.podLister == nil {
		return nil
	}
	selector, _ := labels.Parse(loxilbIngressSelector)
	all, err := h.podLister.List(selector)
	if err != nil {
		klog.Errorf("unable to list loxilb-ingress pods: %v", err)
		return nil
	}
	pods := make([]*corev1.Pod, 0, len(all))
	for _, pod := range all {
		if pod.DeletionTimestamp == nil {
			pods = append(pods, pod)
		}
	}
	return pods
}

// forwardedForUnread - why loxilb-ingress cannot be taken to read
// forwardedForAnnotation, or "" when every pod of it lists the feature.
//
// With no pod there is none that passes the annotation by, so nothing is
// held back: while a lone pod is replaced, the Ingresses keep the annotation
// and the pod that comes starts with it. Taking it off for that while would
// have the pod on its way out, and the new one until the annotation is back,
// hand the backends the X-Forwarded-For the client sent.
func (h *HTTPRouteManager) forwardedForUnread() string {
	var without []string
	for _, pod := range h.loxilbIngressPods() {
		if !listsIngressFeature(pod, ingressFeatureForwardedFor) {
			without = append(without, pod.Namespace+"/"+pod.Name)
		}
	}
	if len(without) == 0 {
		return ""
	}
	sort.Strings(without)
	const named = 3
	which := strings.Join(without, ", ")
	if len(without) > named {
		which = fmt.Sprintf("%s and %d more", strings.Join(without[:named], ", "), len(without)-named)
	}
	noun, verb := "pod", "does"
	if len(without) > 1 {
		noun, verb = "pods", "do"
	}
	return fmt.Sprintf("loxilb-ingress %s %s %s not list %s in the %s annotation",
		noun, which, verb, ingressFeatureForwardedFor, ingressFeaturesAnnotation)
}

// writeForwardedFor - bring annotations, those a route's Ingress on gw
// carries from the route, to what is asked of it, and say what of that is
// not applied; "" when nothing is left out.
//
// What the route says itself stays as it is. What the Gateway asks is written
// only while loxilb-ingress reads it, and not on a direct-loadbalance
// Ingress, on which loxilb-ingress refuses it with a warning.
func (h *HTTPRouteManager) writeForwardedFor(gw *v1.Gateway, annotations map[string]string) string {
	asked, byGateway := forwardedForAsked(gw, annotations)
	if !asked {
		return ""
	}
	if !byGateway {
		if why := h.forwardedForUnread(); why != "" {
			return fmt.Sprintf("its %s is not applied on every loxilb-ingress pod: %s", forwardedForAnnotation, why)
		}
		return ""
	}
	for key := range annotations {
		if strings.HasPrefix(key, directLoadBalanceAnnotationPrefix) {
			return fmt.Sprintf("the Gateway's %s is not applied: loxilb-ingress does not take it on a direct-loadbalance Ingress",
				forwardedForAnnotation)
		}
	}
	if why := h.forwardedForUnread(); why != "" {
		return fmt.Sprintf("the Gateway's %s is not applied: %s", forwardedForAnnotation, why)
	}
	annotations[forwardedForAnnotation] = "true"
	return ""
}

// forwardedForNotDirect - what a route is told on a listener served by
// direct rules when it is asked for there: the rules are sent without it.
func forwardedForNotDirect(gw *v1.Gateway, route *v1.HTTPRoute) string {
	asked, byGateway := forwardedForAsked(gw, route.Annotations)
	if !asked {
		return ""
	}
	whose := "its"
	if byGateway {
		whose = "the Gateway's"
	}
	return fmt.Sprintf("%s %s is not applied: the listener is served by direct rules, which are sent without it",
		whose, forwardedForAnnotation)
}

// enqueueForwardedForRoutes - queue the routes it is asked for of, by
// themselves or by a Gateway they name: what their Ingresses carry, and what
// they are told, follows what the loxilb-ingress pods list.
func (h *HTTPRouteManager) enqueueForwardedForRoutes() {
	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("unable to list HTTPRoutes: %v", err)
		return
	}
	for _, route := range routes {
		for _, ref := range route.Spec.ParentRefs {
			namespace, name, ok := gatewayOf(route.Namespace, ref)
			if !ok {
				continue
			}
			gw, err := h.gatewayLister.Gateways(namespace).Get(name)
			if err != nil {
				continue
			}
			if asked, _ := forwardedForAsked(gw, route.Annotations); asked {
				h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
				break
			}
		}
	}
}

// loxilbIngressFeaturesChanged - a loxilb-ingress pod came, went, began to
// go, or lists forwarded-for where it did not, or the other way round.
func (h *HTTPRouteManager) loxilbIngressFeaturesChanged(old, cur interface{}) {
	if deleted, ok := cur.(cache.DeletedFinalStateUnknown); ok {
		cur = deleted.Obj
	}
	pod, ok := cur.(*corev1.Pod)
	if !ok {
		return
	}
	if before, ok := old.(*corev1.Pod); ok &&
		listsIngressFeature(before, ingressFeatureForwardedFor) == listsIngressFeature(pod, ingressFeatureForwardedFor) &&
		(before.DeletionTimestamp == nil) == (pod.DeletionTimestamp == nil) {
		return
	}
	h.enqueueForwardedForRoutes()
}
