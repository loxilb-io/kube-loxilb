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
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
)

// A loxilb-ingress pod puts the HTTPS paths of every Ingress on its one port
// 443, and that port asks for a client certificate in one way: as one of the
// Ingresses, the one the port follows, sets it with its loxilb.io/mtls-*
// annotations. An Ingress that sets it otherwise has its HTTPS paths left
// out, and the pod says so on that Ingress, under
// loxilb.io/client-cert-conflict.<pod name>:
//
//	{"generation":3,"owner":"apps/shop-1a2b3c4d","differ":["mode"],"paths":1}
//
// generation - the metadata.generation of the Ingress the pod decided on;
// owner - the Ingress the port follows; differ - what this Ingress asks for
// otherwise (mode, client CA, CN check); paths - the HTTPS paths left out.
// The pod removes the note once it installs the paths.
//
// The route of such an Ingress is told, in its Accepted condition. It stays
// accepted: it attaches as the spec has it, and which Ingress the port
// follows is loxilb-ingress's to decide, so only what a pod wrote is passed
// on. A note is read when its pod is there - one a pod left behind stays on
// the Ingress - and when it is about the Ingress as it is now.

const (
	// clientCertConflictNoteMax - a note longer than this is not one a pod
	// wrote.
	clientCertConflictNoteMax = 1024
	// clientCertConflictDifferMax - how many things a note may say differ.
	clientCertConflictDifferMax = 8
)

// clientCertConflictDiffer - what a note may name as different: a few words.
var clientCertConflictDiffer = regexp.MustCompile(`^[A-Za-z][A-Za-z -]{0,31}$`)

// clientCertConflict - what a loxilb-ingress pod wrote on an Ingress whose
// HTTPS paths it leaves out.
type clientCertConflict struct {
	Generation int64    `json:"generation"`
	Owner      string   `json:"owner"`
	Differ     []string `json:"differ"`
}

// listenerIngressRef - the Ingress that serves a route on a listener.
type listenerIngressRef struct {
	Listener v1.SectionName
	// Key - the Ingress's namespace/name (GenKey).
	Key string
}

// parseClientCertConflict - the note in value, and the Ingress it says the
// port follows. A value that is not such a note is not read: the annotation
// can be written by anyone who may patch the Ingress, and what it says ends
// up in the route's status.
func parseClientCertConflict(value string) (clientCertConflict, types.NamespacedName, bool) {
	var note clientCertConflict
	if len(value) > clientCertConflictNoteMax || json.Unmarshal([]byte(value), &note) != nil {
		return note, types.NamespacedName{}, false
	}
	namespace, name, ok := strings.Cut(note.Owner, "/")
	if !ok || len(validation.IsDNS1123Label(namespace)) > 0 || len(validation.IsDNS1123Subdomain(name)) > 0 {
		return note, types.NamespacedName{}, false
	}
	if len(note.Differ) > clientCertConflictDifferMax {
		return note, types.NamespacedName{}, false
	}
	for _, d := range note.Differ {
		if !clientCertConflictDiffer.MatchString(d) {
			return note, types.NamespacedName{}, false
		}
	}
	return note, types.NamespacedName{Namespace: namespace, Name: name}, true
}

// clientCertConflictNotes - the notes on an Ingress, whatever they say, by
// key.
func clientCertConflictNotes(ing *netv1.Ingress) map[string]string {
	var notes map[string]string
	for key, value := range ing.Annotations {
		if strings.HasPrefix(key, clientCertConflictAnnotationPrefix) {
			if notes == nil {
				notes = map[string]string{}
			}
			notes[key] = value
		}
	}
	return notes
}

// routeOfIngress - the HTTPRoute this manager made ing for.
func (h *HTTPRouteManager) routeOfIngress(ing *netv1.Ingress) (types.NamespacedName, bool) {
	name := ing.Annotations["parent-http-route"]
	if name == "" || ing.Annotations["gateway-api-controller"] != h.gatewayProvider {
		return types.NamespacedName{}, false
	}
	namespace, ok := ing.Annotations[routeNamespaceAnnotation]
	if !ok {
		namespace = ing.Namespace
	}
	return types.NamespacedName{Namespace: namespace, Name: name}, true
}

// loxilbIngressPodNames - the names of the loxilb-ingress pods there are.
func (h *HTTPRouteManager) loxilbIngressPodNames() map[string]bool {
	if h.podLister == nil {
		return nil
	}
	selector, _ := labels.Parse(loxilbIngressSelector)
	pods, err := h.podLister.List(selector)
	if err != nil {
		klog.Errorf("unable to list loxilb-ingress pods: %v", err)
		return nil
	}
	names := make(map[string]bool, len(pods))
	for _, pod := range pods {
		names[pod.Name] = true
	}
	return names
}

// clientCertConflictOf - what the loxilb-ingress pods say of ing: the first
// note, by pod name, of a pod that is there about ing as it is now. The pods
// read the same Ingresses, so they come to say the same.
func (h *HTTPRouteManager) clientCertConflictOf(ing *netv1.Ingress) (clientCertConflict, types.NamespacedName, bool) {
	notes := clientCertConflictNotes(ing)
	if len(notes) == 0 {
		return clientCertConflict{}, types.NamespacedName{}, false
	}
	pods := h.loxilbIngressPodNames()
	keys := make([]string, 0, len(notes))
	for key := range notes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !pods[strings.TrimPrefix(key, clientCertConflictAnnotationPrefix)] {
			continue
		}
		note, owner, ok := parseClientCertConflict(notes[key])
		if !ok {
			klog.V(2).Infof("ingress %s/%s: %s is not a note of loxilb-ingress's and is not read", ing.Namespace, ing.Name, key)
			continue
		}
		if note.Generation != ing.Generation {
			continue
		}
		return note, owner, true
	}
	return clientCertConflict{}, types.NamespacedName{}, false
}

// clientCertConflictNote - what a route is told of its Ingress ing whose
// HTTPS paths loxilb-ingress leaves out, or "" when no pod says it does.
//
// The Ingress the port follows is named by the route it was made for, which
// is where its setting is changed.
func (h *HTTPRouteManager) clientCertConflictNote(route *v1.HTTPRoute, ing *netv1.Ingress) string {
	note, owner, ok := h.clientCertConflictOf(ing)
	if !ok {
		return ""
	}

	follows := fmt.Sprintf("Ingress %s/%s", owner.Namespace, owner.Name)
	asks := "this route asks"
	if h.ingressLister != nil {
		if owning, err := h.ingressLister.Ingresses(owner.Namespace).Get(owner.Name); err == nil {
			if of, ok := h.routeOfIngress(owning); ok {
				follows = fmt.Sprintf("HTTPRoute %s/%s", of.Namespace, of.Name)
				if of.Namespace == route.Namespace && of.Name == route.Name {
					// Its own, for another listener: the two Ingresses do
					// not carry the same annotations (routeIngressAnnotations).
					follows = fmt.Sprintf("this route's Ingress %s/%s", owner.Namespace, owner.Name)
					asks = fmt.Sprintf("its Ingress %s/%s asks", ing.Namespace, ing.Name)
				}
			}
		}
	}

	return fmt.Sprintf("loxilb-ingress does not install its HTTPS paths: port 443 follows the client certificate setting of %s, and %s for %s",
		follows, asks, differentSetting(note.Differ))
}

// differentSetting - "a different mode and client CA", from what a note says
// differs.
func differentSetting(differ []string) string {
	switch n := len(differ); n {
	case 0:
		return "a different one"
	case 1:
		return "a different " + differ[0]
	default:
		return "a different " + strings.Join(differ[:n-1], ", ") + " and " + differ[n-1]
	}
}

// noteClientCertConflicts - add to each parent what loxilb-ingress leaves out
// of the Ingresses its listeners serve the route with, as they are in
// applied, by namespace/name.
func (h *HTTPRouteManager) noteClientCertConflicts(route *v1.HTTPRoute, parents []parentAttachment, applied map[string]*netv1.Ingress) {
	said := map[string]string{}
	for i := range parents {
		for _, ref := range parents[i].Ingresses {
			ing := applied[ref.Key]
			if ing == nil {
				continue
			}
			note, ok := said[ref.Key]
			if !ok {
				note = h.clientCertConflictNote(route, ing)
				said[ref.Key] = note
			}
			if note != "" {
				parents[i].addListenerNote(ref.Listener, note)
			}
		}
	}
}

// addListenerNote - add note to what the parent's listener leaves out of the
// route.
func (p *parentAttachment) addListenerNote(listener v1.SectionName, note string) {
	prefix := fmt.Sprintf("listener %s: ", listener)
	for i, have := range p.Notes {
		if strings.HasPrefix(have, prefix) {
			p.Notes[i] = have + "; " + note
			return
		}
	}
	p.Notes = append(p.Notes, prefix+note)
}

// ingressNoted - queue the route of an Ingress whose notes changed, or whose
// generation did, which decides the notes that are read.
func (h *HTTPRouteManager) ingressNoted(old, cur interface{}) {
	ing, ok := cur.(*netv1.Ingress)
	if !ok {
		return
	}
	notes := clientCertConflictNotes(ing)
	if before, ok := old.(*netv1.Ingress); ok {
		was := clientCertConflictNotes(before)
		if maps.Equal(was, notes) && (len(notes) == 0 || before.Generation == ing.Generation) {
			return
		}
	} else if len(notes) == 0 {
		return
	}
	if route, ok := h.routeOfIngress(ing); ok {
		h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
	}
}

// loxilbIngressPodCameOrWent - queue the routes whose Ingresses carry a note
// of the pod's: it is read only while the pod is there, and an Ingress can be
// seen with the note before its pod is.
func (h *HTTPRouteManager) loxilbIngressPodCameOrWent(obj interface{}) {
	if deleted, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = deleted.Obj
	}
	pod, ok := obj.(*corev1.Pod)
	if !ok || h.ingressLister == nil {
		return
	}
	ingresses, err := h.ingressLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("unable to list Ingresses: %v", err)
		return
	}
	for _, ing := range ingresses {
		if _, noted := ing.Annotations[clientCertConflictAnnotationPrefix+pod.Name]; !noted {
			continue
		}
		if route, ok := h.routeOfIngress(ing); ok {
			h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
		}
	}
}
