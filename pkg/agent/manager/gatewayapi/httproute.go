/*
* Copyright (c) 2024 NetLOX Inc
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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	clientset "k8s.io/client-go/kubernetes"
	corev1lister "k8s.io/client-go/listers/core/v1"
	netlister "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"

	v1 "sigs.k8s.io/gateway-api/apis/v1"
	sigsclientset "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"
	"sigs.k8s.io/gateway-api/pkg/client/informers/externalversions"
	sigs_v1_informer "sigs.k8s.io/gateway-api/pkg/client/informers/externalversions/apis/v1"
	sigs_v1_lister "sigs.k8s.io/gateway-api/pkg/client/listers/apis/v1"

	"github.com/loxilb-io/kube-loxilb/pkg/agent/config"
)

const (
	httpRouteMgrName              = "HTTPRouteManager"
	httpRouteRuleServiceCreate    = "create"
	httpRouteRuleServiceDuplicate = "duplicate"
	httpRouteRuleServiceUpdate    = "update"

	httpPort  = 80
	httpsPort = 443
)

type HTTPRouteManager struct {
	kubeClient            clientset.Interface
	sigsClient            sigsclientset.Interface
	networkConfig         *config.NetworkConfig
	gatewayProvider       string
	httpRouteInformer     sigs_v1_informer.HTTPRouteInformer
	httpRouteLister       sigs_v1_lister.HTTPRouteLister
	httpRouteListerSynced cache.InformerSynced
	gatewayLister         sigs_v1_lister.GatewayLister
	gatewayListerSynced   cache.InformerSynced
	// The class says whether a Gateway is this controller's to serve.
	gatewayClassLister       sigs_v1_lister.GatewayClassLister
	gatewayClassListerSynced cache.InformerSynced
	// For a listener that takes routes from the namespaces a selector picks.
	namespaceLister       corev1lister.NamespaceLister
	namespaceListerSynced cache.InformerSynced
	// What a backendRef into another namespace needs.
	referenceGrants *ReferenceGrants
	// Whether a backendRef to a Service resolves.
	serviceLister       corev1lister.ServiceLister
	serviceListerSynced cache.InformerSynced
	// Whether InferencePool backendRefs are served at all.
	servesInferencePools bool
	// directPeers - set when routes may be served directly on a Gateway's
	// listeners (direct.go). A listener the ingress service does not carry
	// then gets no Ingress.
	directPeers DirectPeers
	// rulesWithoutEndpoints - as the Gateway manager's, so that the route's
	// status says what its direct rules come to.
	rulesWithoutEndpoints RulesWithoutEndpoints
	// wildcardHosts - as the Gateway manager's, so that the route's status
	// says what its direct rules are.
	wildcardHosts WildcardHosts
	// What the loxilb-ingress pods note on a route's Ingress, read into the
	// route's status (client_cert_conflict.go): the Ingresses, for a note
	// that comes or goes and for the route of the Ingress one names, and
	// the pods, whose notes are read while they are there.
	ingressLister       netlister.IngressLister
	ingressListerSynced cache.InformerSynced
	podLister           corev1lister.PodLister
	podListerSynced     cache.InformerSynced

	queue workqueue.RateLimitingInterface
}

type HTTPRouteQueueEntry struct {
	namespace string
	name      string
}

func NewHTTPRouteManager(
	kubeClient clientset.Interface,
	sigsClient sigsclientset.Interface,
	networkConfig *config.NetworkConfig,
	kubeInformerFactory informers.SharedInformerFactory,
	sigsInformerFactory externalversions.SharedInformerFactory,
	referenceGrants *ReferenceGrants) *HTTPRouteManager {

	httpRouteInformer := sigsInformerFactory.Gateway().V1().HTTPRoutes()
	gatewayInformer := sigsInformerFactory.Gateway().V1().Gateways()
	gatewayClassInformer := sigsInformerFactory.Gateway().V1().GatewayClasses()
	namespaceInformer := kubeInformerFactory.Core().V1().Namespaces()
	serviceInformer := kubeInformerFactory.Core().V1().Services()
	ingressInformer := kubeInformerFactory.Networking().V1().Ingresses()
	podInformer := kubeInformerFactory.Core().V1().Pods()
	manager := &HTTPRouteManager{
		kubeClient:            kubeClient,
		sigsClient:            sigsClient,
		networkConfig:         networkConfig,
		gatewayProvider:       networkConfig.LoxilbGatewayClass,
		httpRouteInformer:     httpRouteInformer,
		httpRouteLister:       httpRouteInformer.Lister(),
		httpRouteListerSynced: httpRouteInformer.Informer().HasSynced,
		gatewayLister:         gatewayInformer.Lister(),
		gatewayListerSynced:   gatewayInformer.Informer().HasSynced,

		gatewayClassLister:       gatewayClassInformer.Lister(),
		gatewayClassListerSynced: gatewayClassInformer.Informer().HasSynced,
		namespaceLister:          namespaceInformer.Lister(),
		namespaceListerSynced:    namespaceInformer.Informer().HasSynced,
		referenceGrants:          referenceGrants,
		serviceLister:            serviceInformer.Lister(),
		serviceListerSynced:      serviceInformer.Informer().HasSynced,
		ingressLister:            ingressInformer.Lister(),
		ingressListerSynced:      ingressInformer.Informer().HasSynced,
		podLister:                podInformer.Lister(),
		podListerSynced:          podInformer.Informer().HasSynced,

		queue: workqueue.NewNamedRateLimitingQueue(workqueue.NewItemExponentialFailureRateLimiter(minRetryDelay, maxRetryDelay), "httpRoute"),
	}

	// A route that comes, changes or goes can move a host and path between
	// routes (httproute_precedence.go); a status write changes nothing the
	// others read.
	manager.httpRouteInformer.Informer().AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			AddFunc: func(cur interface{}) {
				manager.enqueueObject(cur)
				manager.enqueueCompetitors(routeOf(cur))
				manager.enqueuePoolNeighbours(routeOf(cur))
			},
			UpdateFunc: func(old, cur interface{}) {
				manager.enqueueObject(cur)
				if o, c := routeOf(old), routeOf(cur); o != nil && c != nil && o.Generation != c.Generation {
					manager.enqueueCompetitors(o, c)
					manager.enqueuePoolNeighbours(o, c)
				}
			},
			DeleteFunc: func(old interface{}) {
				manager.enqueueObject(old)
				manager.enqueueCompetitors(routeOf(old))
				manager.enqueuePoolNeighbours(routeOf(old))
			},
		},
	)

	// What a route attaches to is read from its Gateways, so a change to one
	// has to reach the routes that name it.
	gatewayInformer.Informer().AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			AddFunc: func(cur interface{}) {
				manager.enqueueGatewayRoutes(cur)
			},
			UpdateFunc: manager.gatewayUpdated,
			DeleteFunc: func(old interface{}) {
				manager.enqueueGatewayRoutes(old)
			},
		},
	)

	// A Gateway is served only once its class names this controller, and
	// the class may come after it. Its controllerName cannot change.
	gatewayClassInformer.Informer().AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			AddFunc: func(cur interface{}) {
				manager.enqueueClassRoutes(cur)
			},
			DeleteFunc: func(old interface{}) {
				manager.enqueueClassRoutes(old)
			},
		},
	)

	// A grant that comes or goes lets in or withdraws the backends its
	// routes have in its namespace.
	referenceGrants.AddHandler(manager.referenceGrantChanged)

	// A backend Service that comes or goes resolves or unresolves the routes
	// that name it. One that changes leaves that as it was.
	serviceInformer.Informer().AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			AddFunc: func(cur interface{}) {
				manager.enqueueServiceRoutes(cur)
				manager.ingressServiceChanged(cur)
			},
			UpdateFunc: func(old, cur interface{}) {
				manager.ingressServiceChanged(cur)
			},
			DeleteFunc: func(old interface{}) {
				manager.enqueueServiceRoutes(old)
				manager.ingressServiceChanged(old)
			},
		},
	)

	// A listener can pick the namespaces it takes routes from by label.
	namespaceInformer.Informer().AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			UpdateFunc: manager.namespaceUpdated,
		},
	)

	// A loxilb-ingress pod notes on a route's Ingress that it leaves its
	// HTTPS paths out, which the route's status says. The note counts while
	// its pod is there.
	ingressInformer.Informer().AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			AddFunc:    func(cur interface{}) { manager.ingressNoted(nil, cur) },
			UpdateFunc: manager.ingressNoted,
		},
	)
	podInformer.Informer().AddEventHandler(cache.FilteringResourceEventHandler{
		FilterFunc: isLoxilbIngressPod,
		Handler: cache.ResourceEventHandlerFuncs{
			AddFunc:    manager.loxilbIngressPodCameOrWent,
			DeleteFunc: manager.loxilbIngressPodCameOrWent,
		},
	})
	// The pods list what loxilb-ingress reads of an Ingress's annotations,
	// which decides whether forwarded-for is asked of it (forwarded_for.go).
	podInformer.Informer().AddEventHandler(cache.FilteringResourceEventHandler{
		FilterFunc: isLoxilbIngressPod,
		Handler: cache.ResourceEventHandlerFuncs{
			AddFunc:    func(cur interface{}) { manager.loxilbIngressFeaturesChanged(nil, cur) },
			UpdateFunc: manager.loxilbIngressFeaturesChanged,
			DeleteFunc: func(old interface{}) { manager.loxilbIngressFeaturesChanged(nil, old) },
		},
	})

	return manager
}

// ServeRoutesDirectly - with the Gateway manager serving routes directly
// where peers allows it, leave the listeners its ingress service does not
// carry without an Ingress, and report what a direct rule cannot hold.
func (h *HTTPRouteManager) ServeRoutesDirectly(peers DirectPeers) {
	h.directPeers = peers
}

// ServeRulesWithoutEndpoints - as the Gateway manager's: a direct rule
// whose backend is invalid is served, answered 500, while peers takes such
// rules.
func (h *HTTPRouteManager) ServeRulesWithoutEndpoints(peers RulesWithoutEndpoints) {
	h.rulesWithoutEndpoints = peers
}

// ServeWildcardHosts - as the Gateway manager's: a route's wildcard hostname
// is served directly where the peers route by one.
func (h *HTTPRouteManager) ServeWildcardHosts(peers WildcardHosts) {
	h.wildcardHosts = peers
}

// EnqueueAll - queue every HTTPRoute; for a change that may move any of
// them, such as a peer reporting what it is.
func (h *HTTPRouteManager) EnqueueAll() {
	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("unable to list HTTPRoutes: %v", err)
		return
	}
	for _, route := range routes {
		h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
	}
}

// ingressServiceChanged - queue the routes of the Gateway whose ingress
// service it is. Which ports it carries decides which listeners need an
// Ingress.
func (h *HTTPRouteManager) ingressServiceChanged(obj interface{}) {
	if h.directPeers == nil {
		return
	}
	if deletedState, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = deletedState.Obj
	}
	svc, ok := obj.(*corev1.Service)
	if !ok || svc.Annotations["gateway-api-controller"] != h.gatewayProvider {
		return
	}
	gateway := svc.Annotations["parent-gateway"]
	if gateway == "" || svc.Name != gateway+"-ingress-service" {
		return
	}
	if gw, err := h.gatewayLister.Gateways(svc.Namespace).Get(gateway); err == nil {
		h.enqueueGatewayRoutes(gw)
	}
}

// ingressPortsOf - the ports gw's ingress service carries; nil when routes
// are not served directly, and every listener goes through it.
func (h *HTTPRouteManager) ingressPortsOf(gw *v1.Gateway) map[v1.PortNumber]bool {
	if h.directPeers == nil {
		return nil
	}
	ports := map[v1.PortNumber]bool{}
	if h.serviceLister == nil {
		return ports
	}
	svc, err := h.serviceLister.Services(gw.Namespace).Get(gw.Name + "-ingress-service")
	if err != nil {
		return ports
	}
	for _, p := range svc.Spec.Ports {
		ports[v1.PortNumber(p.Port)] = true
	}
	return ports
}

// directOutcome - what the direct rules of a port came to for one route:
// whether any rule of it is served, and why parts of it are not.
func (h *HTTPRouteManager) directOutcome(gw *v1.Gateway, port v1.PortNumber, route types.NamespacedName) (bool, []string) {
	direct, _, held := directPortsOf(gw, h.claimedListenersOf(gw), h.directPeers)
	// A held port stays with the direct routes if they serve it already
	// (direct_handover.go): the ingress service does not carry it.
	if !direct[port] && !(held[port] && !h.ingressPortsOf(gw)[port]) {
		return false, nil
	}
	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		return false, nil
	}
	rules, refusals := directRules(gw, port, directInputs{
		routes: routes, nsLabels: h.namespaceLabels(), grants: h.referenceGrants, services: h.serviceLister,
		withoutEndpoints: h.rulesWithoutEndpoints != nil && h.rulesWithoutEndpoints(),
		wildcardHosts:    h.wildcardHosts != nil && h.wildcardHosts(),
	})
	served := false
	for _, r := range rules {
		if r.route == route {
			served = true
			break
		}
	}
	return served, refusals[route]
}

// claimedListenersOf - the listeners of gw an InferencePool is served on, as
// the Gateway manager reads them (listenersClaimedByInferencePools).
func (h *HTTPRouteManager) claimedListenersOf(gw *v1.Gateway) map[v1.SectionName]bool {
	claimed := map[v1.SectionName]bool{}
	for name := range h.poolClaimsOf(gw) {
		claimed[name] = true
	}
	return claimed
}

// poolClaimsOf - claimedListenersOf, with the route each listener's pool is
// served through.
func (h *HTTPRouteManager) poolClaimsOf(gw *v1.Gateway) map[v1.SectionName]types.NamespacedName {
	if !h.servesInferencePools {
		return nil
	}
	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		return nil
	}
	return poolClaims(gw, routes, h.namespaceLabels())
}

// SetServesInferencePools - say whether the InferencePool backendRefs of a
// route are served, by the inference extension's own manager. A route that
// names one when they are not does not resolve its references.
func (h *HTTPRouteManager) SetServesInferencePools(served bool) {
	h.servesInferencePools = served
}

func (h *HTTPRouteManager) enqueueObject(obj interface{}) {
	if httpRoute := routeOf(obj); httpRoute != nil {
		h.queue.Add(HTTPRouteQueueEntry{httpRoute.Namespace, httpRoute.Name})
	}
}

// routeOf - the HTTPRoute an event carries, or nil.
func routeOf(obj interface{}) *v1.HTTPRoute {
	httpRoute, ok := obj.(*v1.HTTPRoute)
	if !ok {
		deletedState, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			klog.Errorf("Received unexpected object: %v", obj)
			return nil
		}
		// A delete the watch missed arrives as a tombstone. The HTTPRoute
		// is the object it wraps, not the tombstone itself.
		httpRoute, ok = deletedState.Obj.(*v1.HTTPRoute)
		if !ok {
			klog.Errorf("DeletedFinalStateUnknown contains non-HTTPRoute object: %v", deletedState.Obj)
			return nil
		}
	}
	return httpRoute
}

// gatewayUpdated - queue the routes of a Gateway whose spec changed. A status
// write leaves the generation alone and changes nothing a route reads; the
// Gateway manager writes one each time it handles a route's Gateway.
func (h *HTTPRouteManager) gatewayUpdated(old, cur interface{}) {
	oldGw, okOld := old.(*v1.Gateway)
	curGw, okCur := cur.(*v1.Gateway)
	// Asking for forwarded-for is an annotation, which changes no generation.
	if okOld && okCur && oldGw.Generation == curGw.Generation &&
		asksForwardedFor(oldGw.Annotations) == asksForwardedFor(curGw.Annotations) {
		return
	}
	h.enqueueGatewayRoutes(cur)
}

// enqueueGatewayRoutes - queue the HTTPRoutes that name a Gateway as a parent.
func (h *HTTPRouteManager) enqueueGatewayRoutes(obj interface{}) {
	gw, ok := obj.(*v1.Gateway)
	if !ok {
		deletedState, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			klog.Errorf("Received unexpected object: %v", obj)
			return
		}
		gw, ok = deletedState.Obj.(*v1.Gateway)
		if !ok {
			klog.Errorf("DeletedFinalStateUnknown contains non-Gateway object: %v", deletedState.Obj)
			return
		}
	}

	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("gateway %s/%s: unable to list HTTPRoutes: %v", gw.Namespace, gw.Name, err)
		return
	}
	for _, route := range routes {
		for _, ref := range route.Spec.ParentRefs {
			namespace, name, ok := gatewayOf(route.Namespace, ref)
			if ok && namespace == gw.Namespace && name == gw.Name {
				h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
				break
			}
		}
	}
}

// enqueueClassRoutes - queue the routes of every Gateway of a GatewayClass.
func (h *HTTPRouteManager) enqueueClassRoutes(obj interface{}) {
	gc, ok := obj.(*v1.GatewayClass)
	if !ok {
		deletedState, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			klog.Errorf("Received unexpected object: %v", obj)
			return
		}
		gc, ok = deletedState.Obj.(*v1.GatewayClass)
		if !ok {
			klog.Errorf("DeletedFinalStateUnknown contains non-GatewayClass object: %v", deletedState.Obj)
			return
		}
	}

	gateways, err := h.gatewayLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("gatewayClass %s: unable to list gateways: %v", gc.Name, err)
		return
	}
	for _, gw := range gateways {
		if string(gw.Spec.GatewayClassName) == gc.Name {
			h.enqueueGatewayRoutes(gw)
		}
	}
}

// referenceGrantChanged - queue the HTTPRoutes of the namespaces a grant lets
// refer into its own.
func (h *HTTPRouteManager) referenceGrantChanged(spec v1.ReferenceGrantSpec) {
	for _, from := range spec.From {
		if from.Group != v1.GroupName || from.Kind != kindHTTPRoute {
			continue
		}
		routes, err := h.httpRouteLister.HTTPRoutes(string(from.Namespace)).List(labels.Everything())
		if err != nil {
			klog.Errorf("namespace %s: unable to list HTTPRoutes: %v", from.Namespace, err)
			continue
		}
		for _, route := range routes {
			h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
		}
	}
}

// enqueuePoolNeighbours - queue the routes on the Gateways of each of routes
// that names an InferencePool.
//
// A pool takes its listener's port from the other routes there, which their
// status says (routeIngresses). The pool's route coming, changing or going
// changes nothing else of theirs, so nothing else would have them handled
// again.
func (h *HTTPRouteManager) enqueuePoolNeighbours(routes ...*v1.HTTPRoute) {
	if !h.servesInferencePools {
		return
	}
	seen := map[types.NamespacedName]bool{}
	for _, route := range routes {
		if route == nil || len(poolsReferencedBy(route)) == 0 {
			continue
		}
		for _, ref := range route.Spec.ParentRefs {
			namespace, name, ok := gatewayOf(route.Namespace, ref)
			if !ok || seen[types.NamespacedName{Namespace: namespace, Name: name}] {
				continue
			}
			seen[types.NamespacedName{Namespace: namespace, Name: name}] = true
			if gw, err := h.gatewayLister.Gateways(namespace).Get(name); err == nil {
				h.enqueueGatewayRoutes(gw)
			}
		}
	}
}

// namespaceUpdated - queue the routes of a namespace whose labels changed,
// which a listener's namespace selector reads.
func (h *HTTPRouteManager) namespaceUpdated(old, cur interface{}) {
	oldNs, okOld := old.(*corev1.Namespace)
	curNs, okCur := cur.(*corev1.Namespace)
	if !okOld || !okCur || maps.Equal(oldNs.Labels, curNs.Labels) {
		return
	}

	routes, err := h.httpRouteLister.HTTPRoutes(curNs.Name).List(labels.Everything())
	if err != nil {
		klog.Errorf("namespace %s: unable to list HTTPRoutes: %v", curNs.Name, err)
		return
	}
	for _, route := range routes {
		h.queue.Add(HTTPRouteQueueEntry{route.Namespace, route.Name})
	}
	// Whether a pool's route attaches to a listener may have changed, and
	// with it who has the listener's port.
	h.enqueuePoolNeighbours(routes...)
}

func (h *HTTPRouteManager) Run(stopCh <-chan struct{}) {
	defer h.queue.ShutDown()

	klog.Infof("Starting %s", httpRouteMgrName)
	defer klog.Infof("Shutting down %s", httpRouteMgrName)

	if !cache.WaitForNamedCacheSync(
		httpRouteMgrName,
		stopCh,
		h.httpRouteListerSynced,
		h.gatewayListerSynced,
		h.gatewayClassListerSynced,
		h.namespaceListerSynced,
		h.serviceListerSynced,
		h.ingressListerSynced,
		h.podListerSynced) {
		return
	}
	if !h.referenceGrants.WaitForSync(stopCh) {
		return
	}

	for i := 0; i < defaultWorkers; i++ {
		go wait.Until(h.worker, time.Second, stopCh)
	}
	<-stopCh
}

func (h *HTTPRouteManager) worker() {
	for h.processNextWorkItem() {
	}
}

func (h *HTTPRouteManager) processNextWorkItem() bool {
	obj, quit := h.queue.Get()
	if quit {
		return false
	}
	defer h.queue.Done(obj)

	if key, ok := obj.(HTTPRouteQueueEntry); !ok {
		h.queue.Forget(obj)
		klog.Errorf("Expected string in work queue but got %#v", obj)
		return true
	} else if err := h.reconcile(key.namespace, key.name); err == nil {
		h.queue.Forget(obj)
	} else {
		h.queue.AddRateLimited(obj)
		klog.Errorf("Error syncing httpRoute %s/%s, requeuing. Error: %v", key.namespace, key.name, err)
	}
	return true
}

func (h *HTTPRouteManager) reconcile(namespace, name string) error {
	httpRoute, err := h.httpRouteLister.HTTPRoutes(namespace).Get(name)
	if err != nil {
		if errors.IsNotFound(err) {
			// object not found, could have been deleted after
			// reconcile request, hence don't requeue
			return h.deleteHTTPRoute(namespace, name)
		}
		return err
	}

	return h.syncHTTPRoute(httpRoute)
}

// syncHTTPRoute - make the route's Ingresses what its attachments call for:
// one for each listener it attaches to, and none for a listener it left.
func (h *HTTPRouteManager) syncHTTPRoute(httpRoute *v1.HTTPRoute) error {
	ctx, cancel := context.WithTimeout(context.Background(), contextTimeout)
	defer cancel()

	// Said here, once per route, rather than where the references are
	// resolved: that runs from event handlers, once per pool and listener.
	if refs := crossNamespacePoolRefs(httpRoute); len(refs) > 0 {
		klog.Warningf("HTTPRoute %s/%s: InferencePool backendRefs into another namespace are not served (%s); "+
			"the route and the pool have to be in the same namespace",
			httpRoute.Namespace, httpRoute.Name, strings.Join(refs, ", "))
	}

	desired, parents, err := h.routeIngresses(httpRoute)
	if err != nil {
		return err
	}

	existing, err := h.ownedIngresses(ctx, httpRoute.Namespace, httpRoute.Name)
	if err != nil {
		return err
	}

	applied, errs := h.applyIngresses(ctx, httpRoute, desired, existing)

	// What loxilb-ingress leaves out of an Ingress is said of the Ingress
	// as it is now: one changed here is a new generation of it, which the
	// pods have yet to look at.
	h.noteClientCertConflicts(httpRoute, parents, applied)

	// The status says what the route attaches to, which does not wait for
	// its Ingresses; a failure to write them is the route's to retry.
	if err := h.updateRouteStatus(ctx, httpRoute, h.routeParentStatuses(httpRoute, parents)); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return utilerrors.NewAggregate(errs)
	}

	klog.Infof("HTTPRoute %s/%s is reconciled with %d ingresses.", httpRoute.Namespace, httpRoute.Name, len(desired))
	return nil
}

// applyIngresses - create and update the desired Ingresses, then delete the
// route's others. existing and the keys below are namespace/name. What comes
// back is each desired Ingress as it is in the API server now: as written, or
// as it was when the write failed.
//
// An Ingress that moves to another namespace - an HTTPS listener's, when the
// route and its Gateway come to be in different namespaces or in the same -
// is deleted before its replacement is made. loxilb-ingress takes a deleted
// Ingress's hosts' certificates with it, even those another Ingress still
// has: a replacement installed first would be left without its certificate
// until loxilb-ingress handled it again, up to 30 seconds later. Deleted
// first, the replacement registers it again as it is installed.
func (h *HTTPRouteManager) applyIngresses(ctx context.Context, httpRoute *v1.HTTPRoute, desired []*netv1.Ingress, existing map[string]*netv1.Ingress) (map[string]*netv1.Ingress, []error) {
	var errs []error
	applied := map[string]*netv1.Ingress{}
	keep := map[string]bool{}
	for _, ing := range desired {
		keep[GenKey(ing.Namespace, ing.Name)] = true
	}

	deleteIngress := func(ing *netv1.Ingress, why string) bool {
		err := h.kubeClient.NetworkingV1().Ingresses(ing.Namespace).Delete(ctx, ing.Name, metav1.DeleteOptions{})
		if err != nil && !errors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("HTTPRoute %s/%s: delete ingress %s/%s: %w", httpRoute.Namespace, httpRoute.Name, ing.Namespace, ing.Name, err))
			return false
		}
		klog.Infof("ingress %s/%s is deleted by HTTPRoute %s/%s - %s", ing.Namespace, ing.Name, httpRoute.Namespace, httpRoute.Name, why)
		return true
	}

	gone := map[string]bool{}
	for key, ing := range existing {
		if !keep[key] && movedElsewhere(ing, desired) && deleteIngress(ing, "its listener's Ingress is in another namespace now") {
			gone[key] = true
		}
	}

	for _, ing := range desired {
		key := GenKey(ing.Namespace, ing.Name)
		now, err := h.applyIngress(ctx, httpRoute, ing, existing[key])
		if err != nil {
			errs = append(errs, err)
			now = existing[key]
		}
		if now != nil {
			applied[key] = now
		}
	}
	if len(errs) > 0 {
		// The Ingresses left over stay until the rest are in place. One of
		// them may still be serving a listener whose new Ingress failed.
		return applied, errs
	}

	for key, ing := range existing {
		if keep[key] || gone[key] {
			continue
		}
		deleteIngress(ing, "no listener it attaches to needs it")
	}
	return applied, errs
}

// movedElsewhere - whether a desired Ingress is for the same Gateway listener
// as ing, in another namespace.
func movedElsewhere(ing *netv1.Ingress, desired []*netv1.Ingress) bool {
	listener, gw, gwNamespace := ing.Annotations["parent-listener"], ing.Annotations["parent-gateway"], ing.Annotations["parent-gateway-namespace"]
	if listener == "" || gw == "" || gwNamespace == "" {
		return false
	}
	for _, d := range desired {
		if d.Namespace != ing.Namespace && d.Annotations["parent-listener"] == listener &&
			d.Annotations["parent-gateway"] == gw && d.Annotations["parent-gateway-namespace"] == gwNamespace {
			return true
		}
	}
	return false
}

func (h *HTTPRouteManager) deleteHTTPRoute(namespace, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), contextTimeout)
	defer cancel()

	if err := h.deleteRouteIngresses(ctx, namespace, name); err != nil {
		return err
	}

	klog.Infof("HTTPRoute %s is deleted.", name)
	return nil
}

// deleteRouteIngresses - remove the Ingresses this manager made for the route.
func (h *HTTPRouteManager) deleteRouteIngresses(ctx context.Context, namespace, name string) error {
	owned, err := h.ownedIngresses(ctx, namespace, name)
	if err != nil {
		return err
	}

	for _, ing := range owned {
		err = h.kubeClient.NetworkingV1().Ingresses(ing.Namespace).Delete(ctx, ing.Name, metav1.DeleteOptions{})
		if err != nil && !errors.IsNotFound(err) {
			klog.Errorf("HTTPRoute: delete ingress %s/%s failure. err: %v", ing.Namespace, ing.Name, err)
			return err
		}
		klog.Infof("ingress %s/%s is deleted by HTTPRoute %s/%s", ing.Namespace, ing.Name, namespace, name)
	}

	return nil
}

// ownedIngresses - the Ingresses this manager made for the route, by
// namespace/name.
//
// They are in the route's namespace, and in a Gateway's for an HTTPS listener
// when the route is elsewhere (ingressPlacement). The route's namespace is in
// an annotation; an Ingress without it is the route's when it is in the
// route's namespace, as every Ingress was before. The route's namespace is
// read whole, for an Ingress made before this manager labeled them; the
// others are found by the label.
func (h *HTTPRouteManager) ownedIngresses(ctx context.Context, namespace, name string) (map[string]*netv1.Ingress, error) {
	owned := map[string]*netv1.Ingress{}
	add := func(items []netv1.Ingress) {
		for i := range items {
			ingress := &items[i]
			if ingress.Annotations["gateway-api-controller"] != h.gatewayProvider ||
				ingress.Annotations["parent-http-route"] != name {
				continue
			}
			routeNamespace, ok := ingress.Annotations[routeNamespaceAnnotation]
			if !ok {
				routeNamespace = ingress.Namespace
			}
			if routeNamespace == namespace {
				owned[GenKey(ingress.Namespace, ingress.Name)] = ingress
			}
		}
	}

	ingList, err := h.kubeClient.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		klog.Errorf("HTTPRoute: get ingresses list (ns: %s) failure. err: %v", namespace, err)
		return nil, err
	}
	add(ingList.Items)

	labeled, err := h.kubeClient.NetworkingV1().Ingresses(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(labels.Set{"implementation": implementation}).String(),
	})
	if err != nil {
		klog.Errorf("HTTPRoute: get ingresses list (labeled implementation=%s) failure. err: %v", implementation, err)
		return nil, err
	}
	add(labeled.Items)
	return owned, nil
}

// findGateway - the Gateway a parentRef names, or nil when it names none that
// exists yet. A Gateway applied after its routes queues them when it comes,
// so the route has nothing to retry until then.
func (h *HTTPRouteManager) findGateway(httpRoute *v1.HTTPRoute, parentRef v1.ParentReference) (*v1.Gateway, error) {
	gatewayNamespace, gatewayName, ok := gatewayOf(httpRoute.Namespace, parentRef)
	if !ok {
		klog.V(4).Infof("HTTPRoute %s/%s: parentRef %s is not a Gateway", httpRoute.Namespace, httpRoute.Name, parentRef.Name)
		return nil, nil
	}

	gateway, err := h.gatewayLister.Gateways(gatewayNamespace).Get(gatewayName)
	if errors.IsNotFound(err) {
		klog.Infof("HTTPRoute %s/%s: gateway %s/%s does not exist yet", httpRoute.Namespace, httpRoute.Name, gatewayNamespace, gatewayName)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("HTTPRoute %s/%s: get gateway %s/%s: %w", httpRoute.Namespace, httpRoute.Name, gatewayNamespace, gatewayName, err)
	}

	return gateway, nil
}

// servesGateway - whether the Gateway's class names this controller. A route
// on another controller's Gateway is that controller's to serve.
func (h *HTTPRouteManager) servesGateway(gw *v1.Gateway) bool {
	gc, err := h.gatewayClassLister.Get(string(gw.Spec.GatewayClassName))
	if err != nil {
		// Its class may not exist yet; it queues the routes when it comes.
		klog.V(4).Infof("gateway %s/%s: gatewayClass %s: %v", gw.Namespace, gw.Name, gw.Spec.GatewayClassName, err)
		return false
	}
	return gc.Spec.ControllerName == v1.GatewayController(h.gatewayProvider)
}

// namespaceLabels - the labels of a namespace, read from the cache.
func (h *HTTPRouteManager) namespaceLabels() namespaceLabels {
	if h.namespaceLister == nil {
		return nil
	}
	return func(name string) (labels.Set, error) {
		ns, err := h.namespaceLister.Get(name)
		if err != nil {
			return nil, err
		}
		return labels.Set(ns.Labels), nil
	}
}

// parentAttachment - what the route came to through one parentRef that names
// a Gateway of this controller's.
type parentAttachment struct {
	Ref        v1.ParentReference
	Attachment routeAttachment
	// Unserved - why a listener the route attaches to cannot serve it, one
	// for each such listener.
	Unserved []string
	// Notes - what listeners that serve the route leave out of it.
	Notes []string
	// Ingresses - the Ingress of each listener that serves the route with
	// one. What loxilb-ingress leaves out of it is added to Notes once the
	// Ingress is written (noteClientCertConflicts).
	Ingresses []listenerIngressRef
}

// routeIngresses - the Ingresses the route should have, one for each listener
// it attaches to that an Ingress can serve it on, and what each of its
// parentRefs to a Gateway of this controller's came to.
func (h *HTTPRouteManager) routeIngresses(httpRoute *v1.HTTPRoute) ([]*netv1.Ingress, []parentAttachment, error) {
	route := attachingRoute{Kind: kindHTTPRoute, Namespace: httpRoute.Namespace, Hostnames: httpRoute.Spec.Hostnames}
	nsLabels := h.namespaceLabels()
	owners := h.ingressPairOwners(nil)

	// A pool is served on an HTTP listener only (poolListener). On an HTTPS
	// one the route is told: it attaches by the spec, and its pools are not
	// served there.
	pools := h.servesInferencePools && len(poolsReferencedBy(httpRoute)) > 0
	services := hasServiceBackend(httpRoute)

	var ingresses []*netv1.Ingress
	var parents []parentAttachment
	seen := map[string]bool{}
	for _, parentRef := range httpRoute.Spec.ParentRefs {
		gateway, err := h.findGateway(httpRoute, parentRef)
		if err != nil {
			return nil, nil, err
		}
		if gateway == nil || !h.servesGateway(gateway) {
			continue
		}

		parent := parentAttachment{Ref: parentRef, Attachment: attachRoute(gateway, parentRef, route, nsLabels)}
		if !parent.Attachment.Accepted() {
			klog.Infof("HTTPRoute %s/%s does not attach to gateway %s/%s (%s): %s",
				httpRoute.Namespace, httpRoute.Name, gateway.Namespace, gateway.Name,
				parent.Attachment.Reason, parent.Attachment.Message)
		}

		// A port a pool is served on is neither on the ingress service nor
		// served directly: the pool has it whole, and a Service backend of
		// any route there is not served. own - the listener this route's own
		// pool is served on through this parentRef.
		taken := claimedPorts(gateway, h.poolClaimsOf(gateway))
		var own v1.SectionName
		if pools {
			if l, _ := poolListener(gateway, httpRoute, parentRef, nsLabels); l != nil {
				own = l.Name
			}
		}

		ingressPorts := h.ingressPortsOf(gateway)
		for _, la := range parent.Attachment.Listeners {
			poolLeftOut := pools && la.Listener.Protocol == v1.HTTPSProtocolType
			if poolLeftOut && !services {
				// Nothing of the route is left for an Ingress to serve.
				parent.Unserved = append(parent.Unserved, fmt.Sprintf("listener %s does not serve the route: %s", la.Listener.Name, poolOnHTTPS))
				continue
			}
			lost := false
			if claim, ok := taken[la.Listener.Port]; ok && services {
				lost = true
				why := fmt.Sprintf("port %d is served by an InferencePool (HTTPRoute %s/%s on listener %s)",
					la.Listener.Port, claim.route.Namespace, claim.route.Name, claim.listener)
				if la.Listener.Name == own {
					parent.Notes = append(parent.Notes, fmt.Sprintf("listener %s: its Service backendRefs are not served: %s", la.Listener.Name, why))
				} else {
					parent.Unserved = append(parent.Unserved, fmt.Sprintf("listener %s does not serve the route: %s", la.Listener.Name, why))
				}
			}
			if ingressPorts != nil && !ingressPorts[la.Listener.Port] {
				if lost {
					continue
				}
				// Not on the ingress service: served by direct rules, or
				// not at all. What the direct rules leave out of the route
				// is said in its status.
				served, why := h.directOutcome(gateway, la.Listener.Port, types.NamespacedName{Namespace: httpRoute.Namespace, Name: httpRoute.Name})
				if note := forwardedForNotDirect(gateway, httpRoute); served && note != "" {
					why = append(slices.Clone(why), note)
				}
				switch {
				case len(why) == 0:
				case served:
					parent.Notes = append(parent.Notes, fmt.Sprintf("listener %s: %s", la.Listener.Name, strings.Join(why, "; ")))
				default:
					parent.Unserved = append(parent.Unserved, fmt.Sprintf("listener %s does not serve the route: %s", la.Listener.Name, strings.Join(why, "; ")))
				}
				continue
			}
			ing, unserved, notes := h.listenerIngress(httpRoute, gateway, la, owners)
			if lost {
				// Said above, once for the listener. The Ingress is kept
				// as it is: the port coming back to the ingress service
				// finds it there, where one made anew would leave a gap.
				unserved, notes = "", nil
			}
			if unserved != "" {
				klog.Warningf("HTTPRoute %s/%s: gateway %s/%s %s",
					httpRoute.Namespace, httpRoute.Name, gateway.Namespace, gateway.Name, unserved)
				parent.Unserved = append(parent.Unserved, unserved)
			} else if poolLeftOut {
				// Its Service backends are served here, by the Ingress.
				notes = append(notes, "its InferencePool backendRefs are not served: "+poolOnHTTPS)
			}
			if len(notes) > 0 {
				parent.Notes = append(parent.Notes, fmt.Sprintf("listener %s: %s", la.Listener.Name, strings.Join(notes, "; ")))
			}
			if ing == nil {
				continue
			}
			if !lost {
				parent.Ingresses = append(parent.Ingresses, listenerIngressRef{Listener: la.Listener.Name, Key: GenKey(ing.Namespace, ing.Name)})
			}
			// Two parentRefs can select the same listener.
			if seen[GenKey(ing.Namespace, ing.Name)] {
				continue
			}
			seen[GenKey(ing.Namespace, ing.Name)] = true
			ingresses = append(ingresses, ing)
		}
		parents = append(parents, parent)
	}
	return ingresses, parents, nil
}

// hasServiceBackend - whether a rule of route names a Service, the one
// backend an Ingress serves.
func hasServiceBackend(route *v1.HTTPRoute) bool {
	for _, rule := range route.Spec.Rules {
		for _, backendRef := range rule.BackendRefs {
			if classifyBackendRef(backendRef.BackendObjectReference) == backendService {
				return true
			}
		}
	}
	return false
}

// IngressesOn - the Ingresses the routes attached to gw's listeners on port
// have there once gw's ingress service carries the port, as syncHTTPRoute
// writes them.
func (h *HTTPRouteManager) IngressesOn(gw *v1.Gateway, port v1.PortNumber) ([]*netv1.Ingress, error) {
	routes, err := h.httpRouteLister.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	nsLabels := h.namespaceLabels()
	owners := h.ingressPairOwners(&gatewayPort{gateway: types.NamespacedName{Namespace: gw.Namespace, Name: gw.Name}, port: port})

	var ingresses []*netv1.Ingress
	seen := map[string]bool{}
	for _, httpRoute := range routes {
		route := attachingRoute{Kind: kindHTTPRoute, Namespace: httpRoute.Namespace, Hostnames: httpRoute.Spec.Hostnames}
		for _, parentRef := range httpRoute.Spec.ParentRefs {
			namespace, name, ok := gatewayOf(httpRoute.Namespace, parentRef)
			if !ok || namespace != gw.Namespace || name != gw.Name {
				continue
			}
			for _, la := range attachRoute(gw, parentRef, route, nsLabels).Listeners {
				if la.Listener.Port != port {
					continue
				}
				ing, _, _ := h.listenerIngress(httpRoute, gw, la, owners)
				if ing == nil || seen[GenKey(ing.Namespace, ing.Name)] {
					continue
				}
				seen[GenKey(ing.Namespace, ing.Name)] = true
				ingresses = append(ingresses, ing)
			}
		}
	}
	return ingresses, nil
}

// listenerIngressName - the name of the Ingress a route has for one listener.
// The Gateway and listener go in as a hash, which keeps the name inside the
// API's limit and apart from those of the route's other listeners.
func listenerIngressName(route, gwNamespace, gwName string, listener v1.SectionName) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{route, gwNamespace, gwName, string(listener)}, "/")))
	suffix := hex.EncodeToString(sum[:4])

	base := route
	if max := validation.DNS1123SubdomainMaxLength - len(suffix) - 1; len(base) > max {
		base = strings.TrimRight(base[:max], "-.")
	}
	return base + "-" + suffix
}

// crossNamespaceIngressName - the name of the Ingress a route has for an
// HTTPS listener of a Gateway in another namespace, where the Ingress is.
// Routes of the same name from several namespaces meet there, so the route's
// namespace goes into the name and the hash too.
func crossNamespaceIngressName(routeNamespace, route, gwNamespace, gwName string, listener v1.SectionName) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{routeNamespace, route, gwNamespace, gwName, string(listener)}, "/")))
	suffix := hex.EncodeToString(sum[:4])

	base := routeNamespace + "-" + route
	if max := validation.DNS1123SubdomainMaxLength - len(suffix) - 1; len(base) > max {
		base = strings.TrimRight(base[:max], "-.")
	}
	return base + "-" + suffix
}

// ingressPlacement - the namespace and name of the Ingress a route has for a
// listener.
//
// loxilb-ingress reads an Ingress's TLS Secrets from the Ingress's own
// namespace, and a listener's certificates are in its Gateway's. So the
// Ingress for an HTTPS listener is in the Gateway's namespace when the route
// is not. Any other is in the route's, under the name it always had: an
// Ingress whose name or namespace changes is deleted and made again, which
// loxilb-ingress does not take without a gap.
func ingressPlacement(httpRoute *v1.HTTPRoute, gateway *v1.Gateway, listener *v1.Listener) (namespace, name string) {
	if listener.Protocol == v1.HTTPSProtocolType && httpRoute.Namespace != gateway.Namespace {
		return gateway.Namespace, crossNamespaceIngressName(httpRoute.Namespace, httpRoute.Name, gateway.Namespace, gateway.Name, listener.Name)
	}
	return httpRoute.Namespace, listenerIngressName(httpRoute.Name, gateway.Namespace, gateway.Name, listener.Name)
}

// routeIngressAnnotations - the route's annotations its Ingress in namespace
// carries, and the keys of those it does not.
//
// external-backend-service and service-<name>-namespace tell loxilb-ingress
// which namespace a backend is in. They are this manager's to write, from the
// backendRefs a ReferenceGrant permits; a route's own would reach past the
// grants, and are never carried.
//
// loxilb-ingress looks up what an annotation names in the Ingress's
// namespace: the Secrets of loxilb.io/mtls-*, the Service of
// loxilb.io/direct-loadbalance-*. On an Ingress in another namespace than the
// route's - its Gateway's - they would name what is there, the Gateway's
// Secrets among them, so they are not carried.
//
// loxilb.io/programmed.<pod> and loxilb.io/client-cert-conflict.<pod> are
// what the loxilb-ingress pods say of an Ingress. A route's own would say it
// for them, of an Ingress no pod has looked at, and are never carried.
func routeIngressAnnotations(route map[string]string, routeNamespace, namespace string) (map[string]string, []string) {
	carried := make(map[string]string, len(route))
	var left []string
	for key, value := range route {
		switch {
		case key == "external-backend-service",
			strings.HasPrefix(key, "service-") && strings.HasSuffix(key, "-namespace"),
			loxilbIngressNote(key):
			left = append(left, key)
		case namespace != routeNamespace &&
			(strings.HasPrefix(key, "loxilb.io/mtls-") || strings.HasPrefix(key, "loxilb.io/direct-loadbalance-")):
			left = append(left, key)
		default:
			carried[key] = value
		}
	}
	slices.Sort(left)
	return carried, left
}

// listenerCertificateSecrets - the names of the Secrets a listener terminates
// TLS with. A certificateRef of another kind is skipped.
func listenerCertificateSecrets(l *v1.Listener) []string {
	if l.TLS == nil {
		return nil
	}

	var names []string
	for _, ref := range l.TLS.CertificateRefs {
		if ref.Group != nil && *ref.Group != "" {
			continue
		}
		if ref.Kind != nil && *ref.Kind != "Secret" {
			continue
		}
		names = append(names, string(ref.Name))
	}
	return names
}

// listenerIngress - the Ingress that serves a route on one listener it
// attaches to, or nil when there is none to make. unserved says why, when
// the listener cannot serve the route at all, and notes what the Ingress
// leaves out of it.
//
// loxilb-ingress serves every loxilb Ingress on its HTTP port, or on its HTTPS
// port for a host the Ingress has TLS for, whichever listener it came from.
// So an HTTPS listener is served only for hosts with a certificate: one that
// has no hostname, or no Secret, gets no Ingress rather than one that would
// answer in plain HTTP.
//
// A host and path another route has in owners (httproute_precedence.go) is
// left out; nil owners leaves out none. A listener left with nothing but such
// pairs does not serve the route.
func (h *HTTPRouteManager) listenerIngress(httpRoute *v1.HTTPRoute, gateway *v1.Gateway, la listenerAttachment, owners pairOwners) (ing *netv1.Ingress, unserved string, notes []string) {
	return h.ingressFor(httpRoute, gateway, la, owners, true)
}

// ingressFor - listenerIngress, warning of the backendRefs it skips when warn
// is set. Routes are weighed against each other from what each one's Ingresses
// would be (ingressClaims), which is not where to warn about another route.
func (h *HTTPRouteManager) ingressFor(httpRoute *v1.HTTPRoute, gateway *v1.Gateway, la listenerAttachment, owners pairOwners, warn bool) (ing *netv1.Ingress, unserved string, notes []string) {
	listener := la.Listener
	hosts, ok := servedHostnames(gateway, listener, la.Hostnames)
	if !ok {
		klog.V(2).Infof("HTTPRoute %s/%s: every hostname it has on listener %s of gateway %s/%s goes to a more specific listener",
			httpRoute.Namespace, httpRoute.Name, listener.Name, gateway.Namespace, gateway.Name)
		return nil, "", nil
	}

	// An IngressRule without a host serves any.
	hostnames := []string{""}
	if hosts != nil {
		hostnames = hostnames[:0]
		for _, host := range hosts {
			hostnames = append(hostnames, string(host))
		}
	}

	var tls []netv1.IngressTLS
	if listener.Protocol == v1.HTTPSProtocolType {
		if hosts == nil {
			return nil, fmt.Sprintf("listener %s does not serve the route: neither it nor the route names a hostname, "+
				"and loxilb-ingress terminates TLS only for a named host", listener.Name), nil
		}
		secrets := listenerCertificateSecrets(listener)
		if len(secrets) == 0 {
			return nil, fmt.Sprintf("listener %s does not serve the route: it has no Secret to terminate TLS with", listener.Name), nil
		}
		for _, secret := range secrets {
			tls = append(tls, netv1.IngressTLS{SecretName: secret, Hosts: hostnames})
		}
	}

	newIngress := &netv1.Ingress{}
	newIngress.Namespace, newIngress.Name = ingressPlacement(httpRoute, gateway, listener)

	// A copy: the route is the informer's, and the annotations below are not
	// its to carry.
	carried, left := routeIngressAnnotations(httpRoute.Annotations, httpRoute.Namespace, newIngress.Namespace)
	if len(left) > 0 {
		notes = append(notes, fmt.Sprintf("annotations %s are not carried to its Ingress %s/%s", strings.Join(left, ", "), newIngress.Namespace, newIngress.Name))
	}
	newIngress.Annotations = carried
	if note := h.writeForwardedFor(gateway, newIngress.Annotations); note != "" {
		notes = append(notes, note)
	}
	newIngress.Annotations["gateway-api-controller"] = h.gatewayProvider
	newIngress.Annotations["parent-gateway"] = gateway.Name
	newIngress.Annotations["parent-gateway-namespace"] = gateway.Namespace
	newIngress.Annotations["parent-listener"] = string(listener.Name)
	newIngress.Annotations["parent-http-route"] = httpRoute.Name
	newIngress.Annotations[routeNamespaceAnnotation] = httpRoute.Namespace

	newIngress.SetLabels(map[string]string{
		"implementation": implementation,
	})
	ingressClass := "loxilb"
	newIngress.Spec.IngressClassName = &ingressClass
	newIngress.Spec.TLS = tls

	anyPath := false
	routeName := types.NamespacedName{Namespace: httpRoute.Namespace, Name: httpRoute.Name}
	https := listener.Protocol == v1.HTTPSProtocolType
	var taken []string
	addNotes := func(more []string) {
		for _, note := range more {
			if !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
	}
	backendNamespaces := map[string]string{}
	var routePaths []ingressPath
	for ri, rule := range httpRoute.Spec.Rules {
		paths, left := h.rulePaths(httpRoute, ri, rule, newIngress, backendNamespaces, warn)
		addNotes(left)
		routePaths = append(routePaths, paths...)
	}
	routePaths, left = onePathEach(routePaths)
	addNotes(left)

	for ri := range httpRoute.Spec.Rules {
		var paths []netv1.HTTPIngressPath
		for _, p := range routePaths {
			if p.rule == ri {
				paths = append(paths, p.HTTPIngressPath)
			}
		}
		// A rule whose backends are all served elsewhere adds nothing; an
		// IngressRule without paths would make the whole Ingress invalid.
		if len(paths) == 0 {
			continue
		}

		for _, hostname := range hostnames {
			var own []netv1.HTTPIngressPath
			for _, p := range paths {
				if owner, ok := owners.takenBy(ingressPair{https: https, host: hostname, path: normalizePath(p.Path)}, routeName); ok {
					if note := takenNote(hostname, p.Path, owner, gateway); !slices.Contains(taken, note) {
						taken = append(taken, note)
					}
					continue
				}
				own = append(own, p)
			}
			if len(own) == 0 {
				continue
			}
			anyPath = true
			newRule := netv1.IngressRule{
				Host: hostname,
				IngressRuleValue: netv1.IngressRuleValue{
					HTTP: &netv1.HTTPIngressRuleValue{
						Paths: own,
					},
				},
			}
			newIngress.Spec.Rules = append(newIngress.Spec.Rules, newRule)
		}
	}

	if !anyPath && len(taken) > 0 {
		return nil, fmt.Sprintf("listener %s does not serve the route: %s", listener.Name, strings.Join(taken, "; ")), notes
	}
	notes = append(notes, taken...)

	if !anyPath {
		// Every backend is served some other way - an InferencePool becomes a
		// Service of its own manager's - and an Ingress with no rules is
		// refused by the API server anyway.
		klog.V(4).Infof("HTTPRoute %s/%s: no backendRef needs an Ingress", httpRoute.Namespace, httpRoute.Name)
		return nil, "", notes
	}

	return newIngress, "", notes
}

// programmedAnnotationPrefix - the annotations a loxilb-ingress pod notes on
// an Ingress which generation of it it has installed under, one for each pod
// (loxilb.io/programmed.<pod name>).
const programmedAnnotationPrefix = "loxilb.io/programmed."

// clientCertConflictAnnotationPrefix - the annotations under which a
// loxilb-ingress pod notes on an Ingress why it leaves the HTTPS paths out,
// one for each pod (loxilb.io/client-cert-conflict.<pod name>): port 443
// follows the client certificate setting of an older Ingress, and this one
// asks for another.
const clientCertConflictAnnotationPrefix = "loxilb.io/client-cert-conflict."

// loxilbIngressNote - whether an annotation of an Ingress is one the
// loxilb-ingress pods write on it.
func loxilbIngressNote(key string) bool {
	return strings.HasPrefix(key, programmedAnnotationPrefix) || strings.HasPrefix(key, clientCertConflictAnnotationPrefix)
}

// withoutLoxilbIngressNotes - annotations without what the loxilb-ingress
// pods write.
func withoutLoxilbIngressNotes(annotations map[string]string) map[string]string {
	out := maps.Clone(annotations)
	maps.DeleteFunc(out, func(k, _ string) bool { return loxilbIngressNote(k) })
	return out
}

// keepLoxilbIngressNotes - desired, with what the loxilb-ingress pods wrote
// on existing in place of any such annotation desired has.
func keepLoxilbIngressNotes(desired, existing map[string]string) map[string]string {
	out := withoutLoxilbIngressNotes(desired)
	for k, v := range existing {
		if loxilbIngressNote(k) {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// applyIngress - create the Ingress, or bring the route's existing one of that
// name to it. What comes back is the Ingress as it is in the API server now.
func (h *HTTPRouteManager) applyIngress(ctx context.Context, httpRoute *v1.HTTPRoute, desired, existing *netv1.Ingress) (*netv1.Ingress, error) {
	ingresses := h.kubeClient.NetworkingV1().Ingresses(desired.Namespace)

	if existing == nil {
		created, err := ingresses.Create(ctx, desired, metav1.CreateOptions{})
		if errors.IsAlreadyExists(err) {
			// Not among the route's own, so made by someone else; it is
			// not this manager's to overwrite.
			return nil, fmt.Errorf("HTTPRoute %s/%s: ingress %s/%s exists and was not made for the route: %w",
				httpRoute.Namespace, httpRoute.Name, desired.Namespace, desired.Name, err)
		}
		if err != nil {
			return nil, fmt.Errorf("HTTPRoute %s/%s: create ingress %s/%s: %w", httpRoute.Namespace, httpRoute.Name, desired.Namespace, desired.Name, err)
		}
		klog.Infof("ingress %s/%s is created for listener %s of gateway %s/%s", desired.Namespace, desired.Name,
			desired.Annotations["parent-listener"], desired.Annotations["parent-gateway-namespace"], desired.Annotations["parent-gateway"])
		return created, nil
	}

	// The loxilb-ingress pods note on the Ingress which generation of it
	// each has installed (ingress_programmed.go), and why one leaves its
	// HTTPS paths out. The notes are theirs: they are neither compared nor
	// overwritten, and a pod writing one as the Ingress is updated is not a
	// reason to fail.
	if equality.Semantic.DeepEqual(existing.Spec, desired.Spec) &&
		maps.Equal(existing.Labels, desired.Labels) &&
		maps.Equal(withoutLoxilbIngressNotes(existing.Annotations), withoutLoxilbIngressNotes(desired.Annotations)) {
		return existing, nil
	}

	var written *netv1.Ingress
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		updated := existing.DeepCopy()
		updated.Spec = desired.Spec
		updated.Labels = desired.Labels
		updated.Annotations = keepLoxilbIngressNotes(desired.Annotations, existing.Annotations)
		now, err := ingresses.Update(ctx, updated, metav1.UpdateOptions{})
		if errors.IsConflict(err) {
			if fresh, getErr := ingresses.Get(ctx, existing.Name, metav1.GetOptions{}); getErr == nil {
				existing = fresh
			}
		}
		written = now
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("HTTPRoute %s/%s: update ingress %s/%s: %w", httpRoute.Namespace, httpRoute.Name, desired.Namespace, desired.Name, err)
	}
	klog.Infof("ingress %s/%s is updated", desired.Namespace, desired.Name)
	return written, nil
}
