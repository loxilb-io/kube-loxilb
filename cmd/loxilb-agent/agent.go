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

package main

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/loxilb-io/kube-loxilb/pkg/agent/config"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/bgppeer"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/bgppolicyapply"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/bgppolicydefinedsets"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/bgppolicydefinition"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/egress"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/gatewayapi"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/jwtauthprofile"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/loadbalancer"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/loxiurl"
	"github.com/loxilb-io/kube-loxilb/pkg/agent/manager/meta"
	"github.com/loxilb-io/kube-loxilb/pkg/api"
	bgpCRDinformers "github.com/loxilb-io/kube-loxilb/pkg/bgp-client/informers/externalversions"
	egressCRDinformers "github.com/loxilb-io/kube-loxilb/pkg/egress-client/informers/externalversions"
	"github.com/loxilb-io/kube-loxilb/pkg/ippool"
	jwtCRDinformers "github.com/loxilb-io/kube-loxilb/pkg/jwtauthprofile-client/informers/externalversions"
	"github.com/loxilb-io/kube-loxilb/pkg/k8s"
	klbCRDinformers "github.com/loxilb-io/kube-loxilb/pkg/klb-client/informers/externalversions"

	"github.com/loxilb-io/kube-loxilb/pkg/log"

	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	sigsInformer "sigs.k8s.io/gateway-api/pkg/client/informers/externalversions"
	infinformer "sigs.k8s.io/gateway-api-inference-extension/client-go/informers/externalversions"

	tk "github.com/loxilb-io/loxilib"
)

// informerDefaultResync is the default resync period if a handler doesn't specify one.
// Use the same default value as kube-controller-manager:
// https://github.com/kubernetes/kubernetes/blob/release-1.17/pkg/controller/apis/config/v1alpha1/defaults.go#L120
const informerDefaultResync = 12 * time.Hour

var (
	capturedSignals = []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT}
	notifyCh        = make(chan os.Signal, 2)
)

// run starts kube-loxilb with the given options and waits for termination signal.
func run(o *Options) error {
	klog.Info("Starting kube-loxilb:")
	klog.Infof("  Version: %s", Version)
	klog.Infof("  Build: %s", BuildInfo)

	// create k8s Clientset, CRD Clientset and SharedInformerFactory for the given config.
	// TODO: crdClient must be integrated into one.
	k8sClient, _, bgpCRDClient, klbCRDClient, egressClient, k8sExtClient, sigsClient, err := k8s.CreateClients(o.config.ClientConnection, "")
	if err != nil {
		return fmt.Errorf("error creating k8s clients: %v", err)
	}

	informerFactory := informers.NewSharedInformerFactory(k8sClient, informerDefaultResync)
	bgpCRDInformerFactory := bgpCRDinformers.NewSharedInformerFactory(bgpCRDClient, informerDefaultResync)
	BGPPeerInformer := bgpCRDInformerFactory.Bgppeer().V1().BGPPeerServices()
	BGPPolicyDefinedSetInformer := bgpCRDInformerFactory.Bgppolicydefinedsets().V1().BGPPolicyDefinedSetsServices()
	BGPPolicyDefinitionInformer := bgpCRDInformerFactory.Bgppolicydefinition().V1().BGPPolicyDefinitionServices()
	BGPPolicyApplyInformer := bgpCRDInformerFactory.Bgppolicyapply().V1().BGPPolicyApplyServices()

	loxilbURLInformerFactory := klbCRDinformers.NewSharedInformerFactory(klbCRDClient, informerDefaultResync)
	loxilbURLInformer := loxilbURLInformerFactory.Loxiurl().V1().LoxiURLs()

	egressInformerFactory := egressCRDinformers.NewSharedInformerFactory(egressClient, informerDefaultResync)
	egressInformer := egressInformerFactory.Egress().V1().Egresses()
	sigsInformerFactory := sigsInformer.NewSharedInformerFactory(sigsClient, informerDefaultResync)

	// networkReadyCh is used to notify that the Node's network is ready.
	// Functions that rely on the Node's network should wait for the channel to close.
	// networkReadyCh := make(chan struct{})
	// set up signal capture: the first SIGTERM / SIGINT signal is handled gracefully and will
	// cause the stopCh channel to be closed; if another signal is received before the program
	// exits, we will force exit.
	stopCh := RegisterSignalHandlers()

	klog.Infof("URLs: %v", o.config.LoxiURLs)
	klog.Infof("LB Class: %s", o.config.LoxilbLoadBalancerClass)
	klog.Infof("CIDR Pools: %s", o.config.ExternalCIDRPoolDefs)
	klog.Infof("CIDR6 Pools: %s", o.config.ExternalCIDR6PoolDefs)
	klog.Infof("SetBGP: %v", o.config.SetBGP)
	klog.Infof("ListenBGPPort: %v", o.config.ListenBGPPort)
	klog.Infof("eBGPMultiHop: %v", o.config.EBGPMultiHop)
	klog.Infof("SetLBMode: %v", o.config.SetLBMode)
	klog.Infof("ExclIPAM: %v", o.config.ExclIPAM)
	klog.Infof("Monitor: %v", o.config.Monitor)
	klog.Infof("ExtBGPPeers: %v", o.config.ExtBGPPeers)
	klog.Infof("SetRoles: %s", o.config.SetRoles)
	klog.Infof("Zone: %s", o.config.Zone)
	klog.Infof("Zone instances %v", o.config.NumZoneInst)
	klog.Infof("AppendEPs: %v", o.config.AppendEPs)

	networkConfig := &config.NetworkConfig{
		LoxilbURLs:              o.config.LoxiURLs,
		LoxilbLoadBalancerClass: o.config.LoxilbLoadBalancerClass,
		LoxilbGatewayClass:      o.config.LoxilbGatewayClass,
		ExternalCIDRPoolDefs:    o.config.ExternalCIDRPoolDefs,
		ExternalCIDR6PoolDefs:   o.config.ExternalCIDR6PoolDefs,
		SetBGP:                  o.config.SetBGP,
		ListenBGPPort:           o.config.ListenBGPPort,
		EBGPMultiHop:            o.config.EBGPMultiHop,
		SetRoles:                o.config.SetRoles,
		Zone:                    o.config.Zone,
		ExtBGPPeers:             o.config.ExtBGPPeers,
		SetLBMode:               o.config.SetLBMode,
		Monitor:                 o.config.Monitor,
		AppendEPs:               o.config.AppendEPs,
		PrivateCIDR:             o.config.PrivateCIDR,
		ExclIPAM:                o.config.ExclIPAM,
		NumZoneInst:             o.config.NumZoneInst,
		UsePodNetwork:           o.config.UsePodNetwork,
	}

	ipPoolTbl := make(map[string]*ippool.IPPool)

	if len(o.config.ExternalCIDRPoolDefs) > 0 {
		for _, pool := range o.config.ExternalCIDRPoolDefs {
			poolStrSlice := strings.Split(pool, "=")
			// Format is pool1=123.123.123.1/32,pool2=124.124.124.124.1/32
			if len(poolStrSlice) != 2 {
				return fmt.Errorf("externalCIDR %s config is invalid", o.config.ExternalCIDRPoolDefs)
			}

			if _, ok := ipPoolTbl[poolStrSlice[0]]; ok {
				return fmt.Errorf("externalCIDR %s already exists", poolStrSlice)
			}

			ipPool, err := ippool.NewIPPool(tk.IpAllocatorNew(), poolStrSlice[1], !o.config.ExclIPAM)
			if err != nil {
				klog.Errorf("failed to create external IP Pool (CIDR: %s)", networkConfig.ExternalCIDRPoolDefs)
				return err
			}

			ipPoolTbl[poolStrSlice[0]] = ipPool
			klog.Infof("created external IP Pool (CIDR: %s:%s)", poolStrSlice[0], poolStrSlice[1])
		}
	}

	ip6PoolTbl := make(map[string]*ippool.IPPool)

	if len(o.config.ExternalCIDR6PoolDefs) > 0 {
		for _, pool := range o.config.ExternalCIDR6PoolDefs {
			poolStrSlice := strings.Split(pool, "=")
			// Format is pool1=3ffe::1/64,pool2=2001::1/64
			if len(poolStrSlice) != 2 {
				return fmt.Errorf("externalCIDR %s config is invalid", o.config.ExternalCIDR6PoolDefs)
			}

			if _, ok := ip6PoolTbl[poolStrSlice[0]]; ok {
				return fmt.Errorf("externalCIDR %s already exists", poolStrSlice)
			}

			ipPool, err := ippool.NewIPPool(tk.IpAllocatorNew(), poolStrSlice[1], !o.config.ExclIPAM)
			if err != nil {
				klog.Errorf("failed to create external IP Pool (CIDR: %s)", networkConfig.ExternalCIDR6PoolDefs)
				return err
			}
			ip6PoolTbl[poolStrSlice[0]] = ipPool
			klog.Infof("created external IP6 Pool (CIDR: %s:%s)", poolStrSlice[0], poolStrSlice[1])
		}
	}

	//loxilbClients := make([]*api.LoxiClient, 0)
	//loxilbPeerClients := make([]*api.LoxiClient, 0)
	loxilbClients := api.NewLoxiClientPool()
	loxilbPeerClients := api.NewLoxiClientPool()
	loxiLBLiveCh := make(chan *api.LoxiClient, 50)
	loxiLBPurgeCh := make(chan *api.LoxiClient, 5)
	loxiLBDeadCh := make(chan struct{}, 64)
	ticker := time.NewTicker(20 * time.Second)

	if len(networkConfig.LoxilbURLs) > 0 {
		for _, lbURL := range networkConfig.LoxilbURLs {
			loxilbClient, err := api.NewLoxiClient(lbURL, loxiLBLiveCh, loxiLBDeadCh, false, false, "", o.config.Zone, o.config.NumZoneInst)
			if err != nil {
				return err
			}
			loxilbClients.AddLoxiClient(loxilbClient)
		}
	}

	lbManager := loadbalancer.NewLoadBalancerManager(
		k8sClient,
		loxilbClients,
		loxilbPeerClients,
		ipPoolTbl,
		ip6PoolTbl,
		networkConfig,
		informerFactory,
	)

	BgpPeerManager := bgppeer.NewBGPPeerManager(
		k8sClient,
		bgpCRDClient,
		networkConfig,
		BGPPeerInformer,
		loxilbClients,
	)

	BGPPolicyDefinedSetsManager := bgppolicydefinedsets.NewBGPPolicyDefinedSetsManager(
		k8sClient,
		bgpCRDClient,
		networkConfig,
		BGPPolicyDefinedSetInformer,
		loxilbClients,
	)

	BGPPolicyDefinitionManager := bgppolicydefinition.NewBGPPolicyDefinitionManager(
		k8sClient,
		bgpCRDClient,
		networkConfig,
		BGPPolicyDefinitionInformer,
		loxilbClients,
	)
	BGPPolicyApplyManager := bgppolicyapply.NewBGPPolicyApplyManager(
		k8sClient,
		bgpCRDClient,
		networkConfig,
		BGPPolicyApplyInformer,
		loxilbClients,
	)

	loxilbURLMgr := loxiurl.NewLoxiLBURLManager(
		k8sClient,
		k8sExtClient,
		klbCRDClient,
		networkConfig,
		loxilbURLInformer,
		lbManager,
	)

	egressMgr := egress.NewEgressManager(
		k8sClient,
		k8sExtClient,
		egressClient,
		networkConfig,
		egressInformer,
		loxilbClients,
	)

	metaMgr := meta.NewMetaManager(
		k8sClient,
		networkConfig,
		informerFactory,
		loxilbClients,
	)

	go func() {
		for {
			select {
			case <-loxiLBDeadCh:
				if networkConfig.SetRoles != "" {
					klog.Infof("Running select-roles")
					lbManager.SelectLoxiLBRoles(true, lbManager.ClientSelMasterCh)
				}
			case alive := <-loxiLBLiveCh:
				klog.Infof("Client alive : %s", alive.Host)
				lbManager.ClientAliveCh <- alive
				egressMgr.ClientAliveCh <- alive
			case dead := <-loxiLBDeadCh:
				lbManager.ClientDeadCh <- dead
			case purged := <-loxiLBPurgeCh:
				lbManager.ClientPurgeCh <- purged
			case <-ticker.C:
				if len(networkConfig.LoxilbURLs) <= 0 {
					lbManager.DiscoverLoxiLBServices(loxiLBLiveCh, loxiLBDeadCh, loxiLBPurgeCh, o.config.ExcludeRoleList)
				}
				lbManager.DiscoverLoxiLBPeerServices(loxiLBLiveCh, loxiLBDeadCh, loxiLBPurgeCh)

				if networkConfig.SetRoles != "" {
					lbManager.SelectLoxiLBRoles(true, lbManager.ClientSelMasterCh)
				}
			case <-stopCh:
				return
			}
		}
	}()
	log.StartLogFileNumberMonitor(stopCh)
	informerFactory.Start(stopCh)

	// A gateway route Service is trusted once its Gateway controls it. Given
	// before the manager runs, so that none is judged without the Gateways;
	// they sync with the other Gateway API informers further down.
	if o.config.EnableGatewayAPI {
		gateways := sigsInformerFactory.Gateway().V1().Gateways()
		lbManager.SetGatewayLister(gateways.Lister(), gateways.Informer().HasSynced)
	}
	// A Service with the InferencePool label shares its Gateway listener only
	// once the InferencePool manager says it made it. Without that manager
	// none is a pool's; with it, none is decided on until it is built below.
	if !o.config.EnableGatewayAPI || !o.config.EnableInferenceExtension {
		lbManager.SetPoolServiceCheck(loadbalancer.NoPoolServices)
	}

	go lbManager.Run(stopCh)

	// JWT auth profiles go on the gateway peers once the JWTAuthProfile CRD
	// exists. Until then, and on a cluster without it, rules naming a profile
	// go as they are and the gateway answers for the profile.
	jwtCRDClient, err := k8s.CreateJWTAuthProfileClient(o.config.ClientConnection, "")
	if err != nil {
		return fmt.Errorf("error creating JWTAuthProfile client: %v", err)
	}
	jwtCRDInformerFactory := jwtCRDinformers.NewSharedInformerFactory(jwtCRDClient, informerDefaultResync)
	jwtProfileManager := jwtauthprofile.NewManager(k8sClient, k8sExtClient, jwtCRDClient, jwtCRDInformerFactory, loxilbClients)
	jwtProfileManager.SetOnChange(lbManager.QueueServicesUsingProfile)
	lbManager.SetPeerBackHook(jwtProfileManager.PeerBack)
	go func() {
		if !jwtProfileManager.WaitForCRD(stopCh) {
			return
		}
		jwtCRDInformerFactory.Start(stopCh)
		// Rules are held back for profiles only once the profiles are known;
		// before the sync, every profile would read as missing.
		if !cache.WaitForCacheSync(stopCh, jwtProfileManager.HasSynced) {
			return
		}
		lbManager.SetJWTProfiles(jwtProfileManager)
		jwtProfileManager.Run(stopCh)
	}()

	if o.config.EnableBGPCRDs {
		bgpCRDInformerFactory.Start(stopCh)
		go BgpPeerManager.Run(stopCh)
		go BGPPolicyDefinedSetsManager.Run(stopCh)
		go BGPPolicyDefinitionManager.Run(stopCh)
		go BGPPolicyApplyManager.Run(stopCh)
	}

	go loxilbURLMgr.Start(loxilbURLInformerFactory, stopCh, loxiLBLiveCh, loxiLBDeadCh, loxiLBPurgeCh)
	go egressMgr.Start(egressInformerFactory, stopCh)

	if o.config.EnableK8sMetadata {
		go metaMgr.Run(stopCh)
	}

	// Run gateway API managers
	if o.config.EnableGatewayAPI {
		var ipPool *ippool.IPPool

		for _, pool := range ipPoolTbl {
			ipPool = pool
			break
		}

		gatewayClassManager := gatewayapi.NewGatewayClassManager(
			k8sClient, sigsClient, networkConfig, sigsInformerFactory)

		gatewayManager := gatewayapi.NewGatewayManager(
			k8sClient, sigsClient, networkConfig, ipPool, informerFactory, sigsInformerFactory)

		// What a route refers to in another namespace needs a grant there.
		// The grants are watched once their CRD exists; a route manager
		// waits for them only for a while before it starts.
		referenceGrants := gatewayapi.NewReferenceGrants()
		go referenceGrants.Run(stopCh, k8sExtClient, sigsInformerFactory)

		httpRouteManager := gatewayapi.NewHTTPRouteManager(
			k8sClient, sigsClient, networkConfig, informerFactory, sigsInformerFactory, referenceGrants)
		httpRouteManager.SetServesInferencePools(o.config.EnableInferenceExtension)
		gatewayManager.SetServesInferencePools(o.config.EnableInferenceExtension)

		// HTTPRoutes on HTTP listeners served as gateway rules directly,
		// where every peer is the gateway; the others go through the ingress
		// service as before. A peer that comes up may have changed which.
		if o.config.GatewayAPIDirectRoutes {
			gatewayManager.ServeRoutesDirectly(lbManager.GatewayPeers, referenceGrants, lbManager.ReleasePorts)
			httpRouteManager.ServeRoutesDirectly(lbManager.GatewayPeers)
			// A rule the spec answers 5xx is served so where every peer
			// takes a rule without endpoints; a peer that comes up may
			// have changed whether one does.
			gatewayManager.ServeRulesWithoutEndpoints(lbManager.ServesRulesWithoutEndpoints)
			httpRouteManager.ServeRulesWithoutEndpoints(lbManager.ServesRulesWithoutEndpoints)
			gatewayManager.ServeWildcardHosts(lbManager.ServesWildcardHosts)
			httpRouteManager.ServeWildcardHosts(lbManager.ServesWildcardHosts)
			// A port going back to the ingress service keeps its direct
			// rules until loxilb-ingress and its L4 rule serve it.
			gatewayManager.BringPortsBack(informerFactory, httpRouteManager.IngressesOn, lbManager.InstalledPorts)
			lbManager.SetSyncedHook(gatewayManager.IngressServiceSynced)
			lbManager.SetPeerBackHook(func(*api.LoxiClient) {
				gatewayManager.EnqueueAll()
				httpRouteManager.EnqueueAll()
			})
		}

		// Built before the shared factory starts, because it registers an
		// HTTPRoute handler on it: an InferencePool only learns which Gateway
		// serves it from the route that references it.
		var inferencePoolManager *gatewayapi.InferencePoolManager
		var infInformerFactory infinformer.SharedInformerFactory
		if o.config.EnableInferenceExtension {
			infClient, err := k8s.CreateInferenceClient(o.config.ClientConnection, "")
			if err != nil {
				return fmt.Errorf("error creating inference extension client: %v", err)
			}

			infInformerFactory = infinformer.NewSharedInformerFactory(infClient, informerDefaultResync)
			inferencePoolManager = gatewayapi.NewInferencePoolManager(
				k8sClient, k8sExtClient, sigsClient, infClient, networkConfig, informerFactory, sigsInformerFactory, infInformerFactory)
			// The pool manager's informer, shared: what the loadbalancer
			// manager reports on a generated Service reaches its pool too.
			lbManager.SetInferencePoolLister(infInformerFactory.Inference().V1().InferencePools().Lister())
			lbManager.SetPoolServiceCheck(inferencePoolManager.Generated)
		}

		sigsInformerFactory.Start(stopCh)
		// Started already; this starts the informers the managers above
		// added to it since, such as the HTTPRoute manager's Namespaces.
		informerFactory.Start(stopCh)

		go gatewayClassManager.Run(stopCh)
		go gatewayManager.Run(stopCh)

		// TCPRoute and UDPRoute are watched at v1alpha2, the only version the
		// gateway-api module of this build has for them. Gateway API v1.6 CRDs
		// serve them at v1 only, where that watch fails on every retry; such a
		// cluster gets one log line instead and no route manager. The manager
		// is built only once the version is known to be served, so its
		// informer is registered late and the factory is started again for it.
		startRouteManager := func(crdName string, newManager func() l4RouteManager) {
			go func() {
				served, ok := gatewayapi.WaitForServedVersion(stopCh, k8sExtClient, crdName, gatewayapi.RouteWatchVersion)
				if !ok {
					return
				}
				if !served {
					klog.Infof("%s does not serve %s, the only version this build watches; its routes are not handled",
						crdName, gatewayapi.RouteWatchVersion)
					return
				}
				manager := newManager()
				// Its routes count on the Gateway's listeners.
				gatewayManager.CountRoutesOf(manager)
				sigsInformerFactory.Start(stopCh)
				informerFactory.Start(stopCh)
				manager.Run(stopCh)
			}()
		}
		startRouteManager(gatewayapi.TCPRouteCRDName, func() l4RouteManager {
			return gatewayapi.NewTCPRouteManager(k8sClient, sigsClient, networkConfig, informerFactory, sigsInformerFactory, referenceGrants)
		})
		startRouteManager(gatewayapi.UDPRouteCRDName, func() l4RouteManager {
			return gatewayapi.NewUDPRouteManager(k8sClient, sigsClient, networkConfig, informerFactory, sigsInformerFactory, referenceGrants)
		})
		go httpRouteManager.Run(stopCh)

		if inferencePoolManager != nil {
			go func() {
				// The extension's CRDs are installed separately, so start
				// watching only once they exist.
				if !inferencePoolManager.WaitForInferencePoolCRD(stopCh) {
					return
				}
				infInformerFactory.Start(stopCh)
				inferencePoolManager.Run(stopCh)
			}()
		}
	}

	<-stopCh

	klog.Info("Stopping loxilb Agent")
	return nil
}

// l4RouteManager - a TCPRoute or UDPRoute manager.
type l4RouteManager interface {
	Run(<-chan struct{})
	gatewayapi.RouteSource
}

func RegisterSignalHandlers() <-chan struct{} {
	stopCh := make(chan struct{})

	go func() {
		<-notifyCh
		close(stopCh)
		<-notifyCh
		klog.Warning("Received second signal, will force exit")
		klog.Flush()
		os.Exit(1)
	}()

	signal.Notify(notifyCh, capturedSignals...)

	return stopCh
}
