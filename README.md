![build workflow](https://github.com/loxilb-io/kube-loxilb/actions/workflows/docker-publish.yml/badge.svg)  [![Build](https://github.com/loxilb-io/kube-loxilb/actions/workflows/build-check.yml/badge.svg)](https://github.com/loxilb-io/kube-loxilb/actions/workflows/build-check.yml)   

## What is kube-loxilb ?

[kube-loxilb](https://github.com/loxilb-io/kube-loxilb) is loxilb's implementation of kubernetes service load-balancer spec which includes support for load-balancer class, advanced IPAM (shared or exclusive) etc. kube-loxilb runs as a deloyment set in kube-system namespace. This component runs inside k8s cluster to gather information about k8s nodes/reachability/LB services etc but in itself does not implement packet/session load-balancing. It is done by [loxilb](https://github.com/loxilb-io/loxilb) which usually runs outside the cluster as an external-LB. 

Many users frequently ask us whether it is possible to run the actual packet/session load-balancing inside the cluster (in worker-nodes or master-nodes). The answer is "yes". loxilb can be run in-cluster or as an external entity. The preferred way is to run <b>kube-loxilb</b> component inside the cluster and provision <b>loxilb</b> docker in any external node/vm as mentioned in this guide. The rationale is to provide users a similar look and feel whether running loxilb in an on-prem or public cloud environment. Public-cloud environments usually run load-balancers/firewalls externally in order to provide a seamless and safe environment for the cloud-native workloads. But users are free to choose any mode (in-cluster mode or external mode) as per convenience and their system architecture. The following blogs give detailed steps for :

1. [Running loxilb in external node with AWS EKS](https://www.loxilb.io/post/loxilb-load-balancer-setup-on-eks)
2. [Running in-cluster LB with K3s for on-prem use-cases](https://www.loxilb.io/post/k8s-nuances-of-in-cluster-external-service-lb-with-loxilb)

This usually leads to another query - Who will be responsible for managing the external node ? On public cloud(s), it is as simple as spawning a new instance in your VPC and launch loxilb docker in it. For on-prem cases, you need to run loxilb docker in a spare node/vm as applicable. loxilb docker is a self-contained entity and easily managed with well-known tools like docker, containerd, podman etc. It can be independently restarted/upgraded anytime and kube-loxilb will make sure all the k8s LB services are properly configured each time. When deploying in-cluster mode, everything is managed by Kubernetes itself with little to no manual intervention.   

## How is kube-loxilb different from loxi-ccm ?

Another loxilb component known as [loxi-ccm](https://github.com/loxilb-io/loxi-ccm) also provides implementation of kubernetes load-balancer spec but it runs as a part of cloud-provider and provides load-balancer life-cycle management as part of it. If one needs to integrate loxilb with their existing cloud-provider implementation, they can use or include loxi-ccm as a part of it. Else, kube-loxilb is the right component to use for all scenarios. It also has the latest loxilb features integrated as development is currently focused on it.   

kube-loxilb is a standalone implementation of kubernetes load-balancer spec which does not depend on cloud-provider. It runs as a kube-system deployment and provisions load-balancer rules in loxilb based on load-balancer class. It only acts on load-balancers services for the LB classes that is provided by itself. This along with loxilb's modularized architecture also allows us to have different load-balancers working together in the same K8s environment. In future, loxi-ccm and kube-loxilb will share the same code base but currently they are maintained separately.   

## Overall topology   

* For external mode, the overall topology including all components should be similar to the following :

![kube-loxilb-Ext-Cluster-LB](https://github.com/loxilb-io/kube-loxilb/assets/75648333/4b760173-c61d-42f2-b72b-95e0ae017db6)

* For in-cluster mode, the overall topology including all components should be similar to the following :

![kube-loxilb-int](https://github.com/loxilb-io/kube-loxilb/assets/75648333/76ffa47f-9c7f-4a44-bc5d-0ba2f41b2fb3)

## How to deploy kube-loxilb ?

* If you have chosen external-mode, please make sure loxilb docker is downloaded and installed properly in a node external to your cluster. One can follow guides [here](https://loxilb-io.github.io/loxilbdocs/run/) or refer to various other [documentation](https://loxilb-io.github.io/loxilbdocs/#how-to-guides) . It is important to have network connectivity from this node to the k8s cluster nodes (where kube-loxilb will eventually run) as seen in the above figure. (PS - This step can be skipped if running in-cluster mode)   

* Download the kube-loxilb config yaml :

```
wget https://github.com/loxilb-io/kube-loxilb/raw/main/manifest/ext-cluster/kube-loxilb.yaml
```

* Modify arguments as per user's needs :

```
        args:
            - --loxiURL=http://12.12.12.1:11111
            - --cidrPools=defaultPool=123.123.123.1/24
            #- --cidrPools=defaultPool=123.123.123.1/24,pool2=124.124.124.1/24
            #- --cidr6Pools=defaultPool=3ffe::1/96
            #- --monitor
            #- --setBGP=65100
            #- --extBGPPeers=50.50.50.1:65101,51.51.51.1:65102
            #- --enableBGPCRDs
            #- --setRoles=0.0.0.0
            #- --setLBMode=1
            #- --setUniqueIP=false
```
        
The arguments have the following meaning :     

| Name | Description |
| ----------- | ----------- |
| loxiURL | API server address of loxilb. This is the docker IP address loxilb docker of Step 1. If unspecified, kube-loxilb assumes loxilb is running in-cluster mode and autoconfigures this. |
| cidrPools | CIDR or IPAddress range to allocate addresses from. By default address allocated are shared for different services(shared Mode). Multiple pools can be defined and any of them can be selected during service creation using "loxilb.io/poolSelect" annotation. cidrPools can be specified as ip-cidr e.g 123.123.123.0/24 or as ip-ranges e.g 192.168.20.100-192.168.20.105 |     
| cidr6Pools | Ipv6 CIDR or IPAddress range to allocate addresses from. By default address allocated are shared for different services(shared Mode). Multiple pools can be defined and any of them can be selected during service creation using "loxilb.io/poolSelect" annotation. |
| monitor | Enable liveness probe for the LB end-points (default : unset) | 
| setBGP | Use specified BGP AS-ID to advertise this service. If not specified BGP will be disabled. Please check [here](https://github.com/loxilb-io/loxilbdocs/blob/main/docs/integrate_bgp_eng.md) how it works. | 
| extBGPPeers | Specifies external BGP peers with appropriate remote AS | 
| setRoles | If present, kube-loxilb arbitrates loxilb role(s) in cluster-mode. Further, it sets a special VIP (selected as sourceIP) to communicate with end-points in full-nat mode. | 
| setLBMode | 0, 1, 2 <br> 0 - default (only DNAT, preserves source-IP) <br> 1 - onearm (source IP is changed to load balancer’s interface IP) <br> 2 - fullNAT (sourceIP is changed to virtual IP) | 
| setUniqueIP | Allocate unique service-IP per LB service (default : false) | 
| externalSecondaryCIDRs | Secondary CIDR or IPAddress ranges to allocate addresses from in case of multi-homing support |   
| enableBGPCRDs | Enable BGP Policy and Peer CRDs |   

Many of the above flags and arguments can be overriden on a per-service basis based on loxilb specific annotation as mentioned below.   

<a name="kube-loxilb-supported-annotations"></a>
* kube-loxilb supported annotations:   
  
| Annotations | Description |
| ----------- | ----------- |
| <b>loxilb.io/multus-nets</b> | When using multus, the multus network can also be used as a service endpoint.Register the multus network name to be used. Only running pods are considered. For KubeVirt virtual machines (virt-launcher pods) the address is taken from the VirtualMachineInstance status of that network (guest agent / pod cache), which also covers guests with a static address on a network without IPAM; this needs read access to <code>virtualmachineinstances.kubevirt.io</code> (included in the manifests) and otherwise falls back to the pod's network-status annotation. If you need to specify a Multus network located in a different namespace from the Service, register it in the `<namespace>/<network-name>` format.   <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: multus-service<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/multus-nets: macvlan1,macvlan2<br>spec:<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;app: pod-01<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;- port: 55002<br>&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 5002<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/poolSelect</b> | You can specify the IP Pool name from which external IP address will be allocated and assigned to the service. If this annotation is not present, it defaults to "defaultPool"<br><br><b>Example:</b><br>metadata:<br>&nbsp;&nbsp;name: sctp-lb1<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/poolSelect: “pool1”<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-test<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 55002<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/poolSelectSecondary</b> | When using the SCTP multi-homing function, you can specify the number of secondary IP Pools(upto 3) from which secondary IP address can be assigned to the service. When used with the loxilb.io/secondaryIPs annotation, the value set in loxilb.io/poolSelectSecondary is ignored. (loxilb.io/secondaryIPs annotation takes precedence)<br><br><b>Example:</b><br>metadata:<br>&nbsp;&nbsp;name: sctp-lb1<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/poolSelectSecondary: “pool2,pool3”<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-test<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 55002<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/secondaryIPs</b> | When using the SCTP multi-homing function, specify the secondary IP to be assigned to the service. Multiple IPs(upto 3) can be specified at the same time using a comma(,). When used with the loxilb.io/poolSelectSecondary annotation, loxilb.io/secondaryIPs takes priority.)<br><br><b>Example:</b><br>metadata:<br>name: sctp-lb-secips<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/lbmode: "fullnat"<br>loxilb.io/secondaryIPs: "1.1.1.1,2.2.2.2"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb-secips<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;type: LoadBalancer|
| <b> loxilb.io/staticIP</b> | Specifies the External IP to assign to the LoadBalancer service. By default, an external IP is assigned within the externalCIDR range set in kube-loxilb, but using the annotation, IPs outside the range can also be statically specified. <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb-fullnat<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/lbmode: "fullnat"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/staticIP: "192.168.255.254"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-fullnat-test<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer|
| <b>loxilb.io/liveness</b> | Set LoxiLB to perform a health check (probe) based endpoint selection(If flag is set, only active endpoints will be selected). The default value is no, and when the value is set to yes, the probe function of the corresponding service is activated.<br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb-fullnat<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/liveness : "yes"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-fullnat-test<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer|
| <b>loxilb.io/lbmode</b> | Set LB mode individually for each service. The values ​​that can be specified: “default”, “onearm”, “fullnat” and "dsr". Please refer to [this](https://loxilb-io.github.io/loxilbdocs/nat/) document for more details.<br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb-fullnat<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/lbmode: "fullnat"<br>&nbsp;&nbsp;&nbsp;&nbsp;spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-fullnat-test<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/ipam</b> | Specify which IPAM mode the service will use. Select one of three options: “ipv4”, “ipv6”, or “ipv6to4”. <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/ipam : "ipv4"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/timeout</b> | Set the session retention time for the service. <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/timeout : "60"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/probetype</b> | Specifies the protocol type to use for endpoint probe operations. You can select one of “udp”, “tcp”, “https”, “http”, “sctp”, “ping”, or “none”. Probetype is set to protocol type, if you are using lbMode as "fullnat" or "onearm". To set it off, use probetype : "none" <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetype : "ping"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer |
| <b>loxilb.io/probeport</b> | Set the port to use for probe operation. It is not applied if the loxilb.io/probetype annotation is not used or if it is of type icmp or none.<br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetype : "tcp"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probeport : "3000"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer  |
| <b>loxilb.io/probereq</b> | Specifies API for the probe request. It is not applied if the loxilb.io/probetype annotation is not used or if it is of type icmp or none.<br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetype : "tcp"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probeport : "3000"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probereq : "health"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer   |
| <b>loxilb.io/proberesp</b> | Specifies the response to the probe request. It is not applied if the loxilb.io/probetype annotation is not used or if it is of type icmp or none.<br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetype : "tcp"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probeport : "3000"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probereq : "health"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/proberesp : "ok"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer   |
| <b>loxilb.io/probetimeout</b> | Specifies the timeout for starting a probe request (in seconds). The default value is 60 seconds <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/liveness : "yes"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetimeout : "10"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer   |
| <b>loxilb.io/proberetries</b> | Specifies the number of probe request retries before considering an endpoint as inoperative. The default value is 2 <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/liveness : "yes"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetimeout : "10"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/proberetries : "3"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer   |
| <b>loxilb.io/epselect</b> | Specifies the algorithm for end-point slection e.g "rr", "hash", "persist", "lc" etc. The default value is roundrobin. The values "chwbl", "gpuaware" and "wrr-hash" additionally require <b>loxilb.io/lbmode: "fullproxy"</b> and a loxilb-inference-gateway backend - see the [Inference gateway guide](INFERENCE_GATEWAY.md). <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/liveness : "yes"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetimeout : "10"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/proberetries : "3"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/epselect : "hash"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer   |
| <b>loxilb.io/usepodnetwork</b> | Whether to select PodIP and targetPort as EndPoints <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: sctp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/liveness : "yes"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/probetimeout : "10"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/proberetries : "3"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/usepodnetwork : "yes"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: sctp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 56004<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: SCTP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 9999<br>&nbsp;&nbsp;type: LoadBalancer   |
| <b>loxilb.io/useproxyprotov2</b> | Whether to enable proxy protocol v2 <br><br><b>Example:</b><br>apiVersion: v1<br>kind: Service<br>metadata:<br>&nbsp;&nbsp;name: tcp-lb<br>&nbsp;&nbsp;annotations:<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/lbmode : "fullnat"<br>&nbsp;&nbsp;&nbsp;&nbsp;loxilb.io/useproxyprotov2 : "yes"<br>spec:<br>&nbsp;&nbsp;loadBalancerClass: loxilb.io/loxilb<br>&nbsp;&nbsp;externalTrafficPolicy: Local<br>&nbsp;&nbsp;selector:<br>&nbsp;&nbsp;&nbsp;&nbsp;what: tcp-lb<br>&nbsp;&nbsp;ports:<br>&nbsp;&nbsp;&nbsp;- port: 80<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;protocol: TCP<br>&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;targetPort: 8080<br>&nbsp;&nbsp;type: LoadBalancer   |

<a name="endpoint-health-monitor-annotations"></a>
* Endpoint health-monitor annotations:

These configure the gateway's per-endpoint health monitor directly, instead of through the `probereq` / `proberesp` escape hatch. The values apply uniformly to every endpoint of the service, which is the normal case for a health check.

All five exist only in loxilb-inference-gateway. Against a plain upstream loxilb the probe path is <b>carried across to `probereq`</b>, which upstream formats into the probe URL, so the path is still honoured; the other four have no upstream equivalent and are dropped, with a `ProbeFieldsDowngraded` event naming which. `expectedCodes` is deliberately not folded into `proberesp` -- that is a body-substring match rather than a status check, and translating one into the other would change what is being tested.

| Annotation | Description |
| ---------- | ----------- |
| <b>loxilb.io/probe-method</b> | HTTP method for the probe. Default `GET`. |
| <b>loxilb.io/probe-path</b> | Probe path, e.g. `"/healthz"`. Must start with `/`. <b>Wins over `loxilb.io/probereq`</b>, which stays available as the escape hatch. |
| <b>loxilb.io/probe-expected-codes</b> | Accepted status codes: `"200"`, a list `"200,202"`, or a range `"200-204"`. Default `"200"`. Replaces the `loxilb.io/proberesp` substring match when set. |
| <b>loxilb.io/probe-http-version</b> | `"1.0"` or `"1.1"`. At `"1.1"` a Host header is sent. |
| <b>loxilb.io/probe-domain</b> | TLS SNI for HTTPS monitors, and the Host header at HTTP/1.1. |

<b>These replace the legacy probe, they do not refine it.</b> loxilb picks one probe mode rather than merging the two configurations, and any one of the five annotations switches it over. In the new mode the check is a status-code match against `probe-expected-codes` (default `"200"`) and <b>`loxilb.io/proberesp` is no longer consulted at all</b>. So a service running `proberesp: "OK"` that adds `probe-domain` purely to fix SNI loses the body check. kube-loxilb raises a `ProbeModeChanged` warning event when both are configured, naming what will actually be checked. One asymmetry: `probe-http-version: "1.0"` on its own does not switch the mode -- only `"1.1"` does.

<b>Setting `probe-domain` turns on HTTP/1.1 for you.</b> The domain is two things at once: it is always the TLS SNI, but it only becomes the Host header at HTTP/1.1. Someone configuring virtual-host health checks would otherwise get SNI and no Host header, with nothing to indicate it, so `probe-http-version` defaults to `"1.1"` whenever `probe-domain` is set. Setting it explicitly to `"1.0"` still wins.

Example:

```yaml
metadata:
  annotations:
    loxilb.io/liveness: "yes"
    loxilb.io/probetype: "https"
    loxilb.io/probe-method: "GET"
    loxilb.io/probe-path: "/healthz"
    loxilb.io/probe-expected-codes: "200-204"
    loxilb.io/probe-domain: "api.example.com"
```

<a name="gateway-only-service-annotations"></a>
* Gateway-only service annotations:

Per-service limits, member timeouts, and TLS/HSTS policy. All twelve exist only in loxilb-inference-gateway. A plain upstream peer in the pool simply does not get them -- the rule is still programmed there without them, with a `GatewayArgsDowngraded` event naming which. They are additive hardening on a rule that works without them, so refusing would be worse than reporting.

kube-loxilb checks that the annotation parses and nothing more. Whether a cipher string is understood, a TLS version supported, or a certificate id present in loxilb's registry is not knowable from the request, so the value goes through and loxilb's own refusal comes back as a `LoxiLBRejected` event on the Service.

| Annotation | Description |
| ---------- | ----------- |
| <b>loxilb.io/connection-limit</b> | Ceiling on simultaneous connections across all endpoints of the service, enforced in eBPF. 0 or unset means unlimited. |
| <b>loxilb.io/timeout-member-connect</b> | Milliseconds to wait for a backend connection. |
| <b>loxilb.io/timeout-member-data</b> | Milliseconds a backend connection may stay idle. loxilb rounds it up to whole seconds. |
| <b>loxilb.io/timeout-tcp-inspect</b> | Milliseconds a client has to send its request headers and, on a TLS listener, to finish its handshake. 0 or unset is loxilb's default, 10000. |
| <b>loxilb.io/tls-ciphers</b> | OpenSSL cipher string, colon-separated -- one string, not a list. |
| <b>loxilb.io/tls-versions</b> | Comma-separated, e.g. `"TLSv1.2,TLSv1.3"`. loxilb collapses it to a min/max range. |
| <b>loxilb.io/alpn-protocols</b> | Comma-separated, e.g. `"h2,http/1.1"`. Advertised on both listener and pool. |
| <b>loxilb.io/hsts-max-age</b> | HSTS `max-age` in seconds. |
| <b>loxilb.io/hsts-include-subdomains</b> | Add `includeSubDomains`. `"true"`/`"yes"`. |
| <b>loxilb.io/hsts-preload</b> | Add `preload`. `"true"`/`"yes"`. |
| <b>loxilb.io/backend-ca-cert-id</b> | Names a CA certificate <b>already registered in loxilb</b>. Distinct from the Secret-mounted `loxilb.io/mtls-backend-ca-secret`: separate mechanism, separate dataplane slot, and the two do not collide. |
| <b>loxilb.io/backend-client-cert-id</b> | The same for the client certificate. |

<b>One value per listener.</b> The connection limit and the three timeouts belong to a listener -- address, port and protocol -- and not to a rule: loxilb keeps one of each for all the fullproxy rules there, and a build that checks it refuses a rule declaring another. Services share a listener when several InferencePools are served through one Gateway listener. kube-loxilb settles it before a rule is sent: the values of the oldest fullproxy Service on the listener hold -- for a Service generated from an InferencePool, the pool's age counts -- and a Service declaring another is not programmed, and has its rules taken back, until they agree. It gets a `ListenerSettingConflict` event naming the annotation and both values. The values are compared as they are sent: an annotation left out and `"0"` are the same, and so is a `timeout-tcp-inspect` of `"10000"`.

Example:

```yaml
metadata:
  annotations:
    loxilb.io/connection-limit: "5000"
    loxilb.io/timeout-member-data: "50000"
    loxilb.io/tls-versions: "TLSv1.2,TLSv1.3"
    loxilb.io/alpn-protocols: "h2,http/1.1"
    loxilb.io/hsts-max-age: "31536000"
    loxilb.io/hsts-include-subdomains: "true"
```

<a name="rule-health-on-the-service"></a>
* Rule health on the Service:

Against a loxilb-inference-gateway, kube-loxilb reads what loxilb says about each rule it programmed and records it on the Service, so a rule loxilb has marked down is visible from Kubernetes instead of only from loxilb's own logs.

It appears in two places. `Service.status.loadBalancer.ingress[].ports[].error` carries a fixed value -- `loxilb.io/RuleDegraded` when some endpoints are down, `loxilb.io/RuleOffline` when none can take traffic, and nothing at all when the rule is healthy. Changes also raise an event, `RuleUnhealthy` when it breaks and `RuleHealthy` when it recovers, naming which loxilb instance reported it.

<b>This needs `loxilb.io/liveness: "yes"`.</b> loxilb checks whether a monitor is configured before it looks at any endpoint, so a service without liveness reports `NO_MONITOR` and carries no health information at all. Without it the field simply stays empty.

A rule fanned out to several instances is reported at its worst: if one instance says the rule is offline, that is what the Service says, because the field exists to answer whether something needs attention. Which instance it was goes in the event. Plain upstream loxilb peers are not consulted -- the sub-resource does not exist there.

<a name="inference-gateway-annotations"></a>
* Inference gateway annotations:

A further set of annotations drives [loxilb-inference-gateway](https://github.com/loxilb-io/loxilb-inference-gateway) as an LLM-serving load balancer: model-name routing, SSE-aware streaming, prefix-cache aware and GPU-aware endpoint selection, KV-cache exact routing, prefill/decode disaggregation, API-key or JWT credential checks, and capacity admission control. They are the `loxilb.io/model-name`, `sse-mode`, `max-stream-duration`, `backend-keepalive-interval`, `session-header-name`, `trace-type`, `cb-enable`, `chwbl-*`, `kv-*`, `pd-*`, `epp-*`, `api-key-auth`, `jwt-auth-profile` and `fc-*` annotations, plus the `chwbl`, `gpuaware` and `wrr-hash` values of `loxilb.io/epselect`.

All of them are documented, with examples for both the Service and the Gateway API way of using them, in the <b>[Inference gateway guide](INFERENCE_GATEWAY.md)</b>.

* Apply the yaml after making necessary changes :

```
kubectl apply -f kube-loxilb.yaml
```
* The above should make sure kube-loxilb is successfully running. Check kube-loxilb is running :   

```
k8s@master:~$ sudo kubectl get pods -A
NAMESPACE         NAME                                        READY   STATUS    RESTARTS   AGE
kube-system       local-path-provisioner-84db5d44d9-pczhz     1/1     Running   0          16h
kube-system       coredns-6799fbcd5-44qpx                     1/1     Running   0          16h
kube-system       metrics-server-67c658944b-t4x5d             1/1     Running   0          16h
kube-system       kube-loxilb-5fb5566999-ll4gs                1/1     Running   0          14h
```

* Finally to create service LB for a workload, we can use and apply the following template yaml   
   
(<b>Note</b> -  Check <b>*loadBalancerClass*</b> and other <b>*loxilb*</b> specific annotation) :

```
        apiVersion: v1
        kind: Service
        metadata:
          name: iperf-service
          annotations:
           # If there is a need to do liveness check from loxilb
           loxilb.io/liveness: "yes"
           # Specify LB mode - one of default, onearm or fullnat 
           loxilb.io/lbmode: "default"
           # Specify loxilb IPAM mode - one of ipv4, ipv6 or ipv6to4 
           loxilb.io/ipam: "ipv4"
           # Specify cidr pool for allocating externalIP
           # If not specified defaults to "defaultPool"
           # loxilb.io/poolSelect: "pool1"
           # Specify cidr pool of secondary networks for multi-homing
           # Only valid for SCTP currently
           # loxilb.io/poolSelectSecondary: "pool2,pool3"
           # Specify a static externalIP for this service
           # loxilb.io/staticIP: "123.123.123.2"
        spec:
          loadBalancerClass: loxilb.io/loxilb
          selector:
            what: perf-test
          ports:
            - port: 55001
              targetPort: 5001
          type: LoadBalancer
        ---
        apiVersion: v1
        kind: Pod
        metadata:
          name: iperf1
          labels:
            what: perf-test
        spec:
          containers:
            - name: iperf
              image: eyes852/ubuntu-iperf-test:0.5
              command:
                - iperf
                - "-s"
              ports:
                - containerPort: 5001
```   

Users can change the above as per their needs.

* Verify LB service is created   

```
k8s@master:~$ sudo kubectl get svc
NAME                TYPE           CLUSTER-IP    EXTERNAL-IP         PORT(S)             AGE
kubernetes          ClusterIP      10.43.0.1     <none>              443/TCP             13h
iperf1              LoadBalancer   10.43.8.156   llb-192.168.80.20   55001:5001/TCP      8m20s
```   

* For more example yaml templates, kindly refer to kube-loxilb's manifest [directory](https://github.com/loxilb-io/kube-loxilb/tree/main/manifest)           

## Additional steps to deploy loxilb (in-cluster) mode

To run loxilb in-cluster mode, the URL argument in [kube-loxilb.yaml](https://github.com/loxilb-io/kube-loxilb/blob/main/manifest/in-cluster/kube-loxilb.yaml) needs to be commented out:   


```
        args:
            #- --loxiURL=http://12.12.12.1:11111
            - --cidrPools=defaultPool=123.123.123.1/24
```   

This enables a self-discovery mode of kube-loxilb where it can find and reach loxilb pods running inside the cluster. Last but not the least we need to create the loxilb pods in cluster :   

```
sudo kubectl apply -f https://github.com/loxilb-io/kube-loxilb/raw/main/manifest/in-cluster/loxilb.yaml
```   

Once all the pods are created, the same can be verified as follows (you can see both kube-loxilb and loxilb components running:   

```
k8s@master:~$ sudo kubectl get pods -A
NAMESPACE         NAME                                        READY   STATUS    RESTARTS   AGE
kube-system       local-path-provisioner-84db5d44d9-pczhz     1/1     Running   0          16h
kube-system       coredns-6799fbcd5-44qpx                     1/1     Running   0          16h
kube-system       metrics-server-67c658944b-t4x5d             1/1     Running   0          16h
kube-system       kube-loxilb-5fb5566999-ll4gs                1/1     Running   0          14h
kube-system       loxilb-lb-mklj2                             1/1     Running   0          13h
kube-system       loxilb-lb-stp5k                             1/1     Running   0          13h
kube-system       loxilb-lb-j8fc6                             1/1     Running   0          13h
kube-system       loxilb-lb-5m85p                             1/1     Running   0          13h
```    

Thereafter, the process of service creation remains the same as explained in previous sections.   

## Gateway API support

kube-loxilb implements Gateway API when started with `--gatewayAPI`. Routes are translated into
Kubernetes objects that the regular kube-loxilb paths already program:

| Resource | API version | Translated into |
|---|---|---|
| GatewayClass | `gateway.networking.k8s.io/v1` | status conditions only |
| Gateway | `gateway.networking.k8s.io/v1` | external IP from the pool + a LoadBalancer Service for HTTP/HTTPS listeners |
| HTTPRoute | `gateway.networking.k8s.io/v1` | Ingress (`ingressClassName: loxilb`) |
| TCPRoute / UDPRoute | `gateway.networking.k8s.io/v1alpha2` | LoadBalancer Service |

**Cluster CRD versions.** The client is built against Gateway API v1.5.1, and the resources above use
API versions that have not changed since v1.0.0, so any Gateway API CRD release from **v1.0.0 onwards**
works. TCPRoute and UDPRoute are only shipped in the Gateway API **experimental channel** - install
that channel if you use them.

Annotations on a route are copied onto the object it generates, so every `loxilb.io/*` annotation
documented above can be set on a Gateway, HTTPRoute, TCPRoute or UDPRoute.

A Gateway's `loxilb.io/*` annotations stay those of the Service made for its HTTP and HTTPS listeners.
One that is added to the Gateway later, changed or removed there is added, changed or removed on the
Service, and the rule on loxilb follows. Such an annotation put on the Service itself is taken off
again; the Service's other annotations are left as they are.

`loxilb.io/external-traffic-policy: Local` on a Gateway sets that Service's `externalTrafficPolicy`,
which a Gateway has no field for. Without it, or with `Cluster`, the Service has `Cluster`. With
`Local`, loxilb sends a connection only to the nodes that run a loxilb-ingress pod, and the pod sees
the address the connection came from: the client's, or loxilb's own with `loxilb.io/lbmode` `onearm` or
`fullnat`. A value that is neither policy leaves `Cluster` and is reported in an event on the Gateway.
A policy set on the Service itself is set back.

The Service says that it is its Gateway's. It is labelled `gateway.networking.k8s.io/gateway-name`
with the Gateway's name and `app.kubernetes.io/managed-by: kube-loxilb`, and each time kube-loxilb
sets its `loxilb.io/*` annotations, its policy or those labels from the Gateway, a `SetFromGateway`
event on the Service says what was changed: `kubectl describe service` shows both.

### Known data-plane limits

An HTTPRoute is served through loxilb-ingress, which terminates HTTPS. With `--gatewayAPIDirectRoutes`,
an HTTP listener whose peers are all loxilb-inference-gateway is served instead by host and path rules on
the gateways themselves; these rules take none of the route's or the Gateway's annotations. Both run on
loxilb-inference-gateway: loxilb-ingress on the one its image is built on, and the direct rules on the
one the peers run. The loxilb-ingress image is built on v0.9.9.1 before its build of 2026-11-26, on
v0.9.9.2 from then, and from its build of 2026-12-08 on v0.9.9.2-28-g9d369d9d, a build of the gateway's
main after v0.9.9.2. These are the gateway's limits up to v0.9.9.2 (2026-11-26). v0.9.9.2 fixes three of
them and that later build two more, for the direct rules on it and for a loxilb-ingress built on it
alike.

- **Upgrade requests (WebSocket), before v0.9.9.2.** A request that asks to upgrade its connection is not
  routed by its host and path: it reaches the backend of one rule of its port, whichever route that rule is
  from, also when no rule has its host. Only on a port with a single rule does it reach the right backend.
  The first request on a connection whose body has the text `Connection: Upgrade` may not reach its
  backend at all. v0.9.9.2 routes and forwards upgrade requests like any other.
- **Wildcard hostnames, before v0.9.9.2.** A route hostname such as `*.example.com` is served by a direct
  rule only when every peer lists `wildcard_host` in its version features, as v0.9.9.2 does; otherwise the
  route's status says it is left out. Through a loxilb-ingress built on an earlier release, such a rule
  is installed but matches no request. On v0.9.9.2 a host with one or more labels in front of the suffix
  is routed, and through loxilb-ingress one with a single label is offered the listener's certificate.
- **Chunked uploads, up to v0.9.9.2.** On HTTP/1.1, a request body without `Content-Length` that is not
  JSON is held in a 1 MiB buffer, and the connection is reset once it reaches about 972 KB. Bodies with
  `Content-Length` stream. v0.9.9.2-28-g9d369d9d passes a chunked body on as it arrives.
- **Slow TLS handshakes, up to v0.9.9.2.** A TLS handshake is given ten tries, 100 ms apart at most, and
  the connection is dropped when it has not finished by then: a client that takes more than about half
  a second for its part, as one with little CPU can, is not served. Handshakes also run one at a time,
  where connections are accepted, so a connection that sends nothing holds the new ones behind it for
  up to a second. v0.9.9.2-28-g9d369d9d gives a handshake 10 s and does not make it wait for another's.
- **Idle connections.** A connection with no bytes either way, a quiet WebSocket included, is closed
  after an inactive timeout, which the gateway takes from the oldest rule of the connection's port, not
  from the rule its requests reach. kube-loxilb gives every direct rule 30 minutes. loxilb-ingress gives
  its rules 30 minutes, or an Ingress's `loxilb.io/timeout` in seconds (at most 86400); before its build
  of 2026-11-24 it gave none, and the gateway took 240 seconds. kube-loxilb carries an HTTPRoute's
  `loxilb.io/timeout` to the route's Ingress, but the value times the connections of the whole port, and
  only while the route's rules are the oldest there: changing it makes them the newest.
- **Host case, before v0.9.9.2.** Hosts compare case-sensitively: a request whose `Host` has upper-case
  letters gets 503. v0.9.9.2 compares them without case. kube-loxilb writes rule hosts in lower case.

The gateway keeps one rule for a host and path, so an Exact and a PathPrefix match of one path are not
both served. Two routes that ask for one host and path, with whichever match, get it by age: the oldest
route has it, then namespace and name, as Gateway API orders routes whose matches tie. A younger route's
Exact match does not go first, as it would in Gateway API: it would take the longer paths of the older
route's PathPrefix with it, and nothing would serve them. The other route leaves the pair out, and its
status names the route the pair is served for. Through loxilb-ingress, the routes of every Gateway are
weighed together: loxilb-ingress serves the Ingresses of all Gateways on one HTTP port and one HTTPS
port, whatever the Gateway's address. So a route of one Gateway can take a host and path from a route of
another, and requests for it to either Gateway reach the first route's backend. With a loxilb-ingress
built before 2026-11-30, a host and path that passes between two routes whose matches differ in type can
be left answering 503 with its rule installed; later builds wait for the other route's rule to go first.

Of one route's matches for one path, one is served as well: a PathPrefix match rather than an Exact one,
then the first by the rules' order. The PathPrefix's rule serves the Exact match's path too, with the
PathPrefix's backend, so no request of the route is left without one.

One route's Ingress asks loxilb-ingress for each of its paths once. An Ingress path carries a path and
one backend: through loxilb-ingress, a match's headers, query parameters and method are not matched, and
a rule's filters are not applied. So of the matches for one path, one without headers, query parameters
or method is served first there, then a PathPrefix one, then the first by the rules' order. A PathPrefix
that ends in `/` is sent without it, as Gateway API matches it. A rule that splits its traffic sends all
of it to its backend with the largest weight, the first on a tie; a backend of weight 0 gets none. A rule
with filters is served without them: its response headers are not set, its path is not rewritten. One
that only redirects has no backend, and is not served. The route stays accepted, and its status says
what is left out and which filters are not applied.

An HTTPRoute's `loxilb.io/mtls-frontend-*` annotations go to its Ingress in the route's own namespace,
and loxilb-ingress asks for client certificates as they say. It does so for its HTTPS port as a whole:
the port takes the setting - the mode, the client CA and the CN check - of the oldest Ingress with HTTPS
paths, and having none of the annotations is a setting too. The HTTPS paths of an Ingress that asks for
another are left out. So a route whose setting differs from that of the oldest route on an HTTPS
listener of any Gateway is not served on its HTTPS listeners until the two agree: routes that need
different settings cannot share the loxilb-ingress pods. Such a route stays accepted. With a
loxilb-ingress built on 2026-12-11 or later, each pod writes why on the route's Ingress, under
`loxilb.io/client-cert-conflict.<pod name>`, and the route's status passes it on:

```
Accepted; listener https: loxilb-ingress does not install its HTTPS paths: port 443 follows the client
certificate setting of HTTPRoute apps/shop, and this route asks for a different mode
```

Port 443 is loxilb-ingress's own, whatever the listener's port. The route named is the one the oldest
Ingress was made for, or that Ingress itself when no route of this controller's has it. What a pod
wrote is read while the pod is there and for the Ingress as it is: after the route changes, the status
says so again once the pods have looked at its new Ingress. With an earlier loxilb-ingress, the Ingress
has a `ClientCertConflict` event and the route's status does not say it.

`loxilb.io/forwarded-for: "true"` on a Gateway has loxilb-ingress write `X-Forwarded-For`,
`X-Forwarded-Proto` and `X-Forwarded-Host` itself on every request of the Gateway's routes, after
removing what the client sent under those names. kube-loxilb writes the annotation on the routes'
Ingresses. A route with the annotation of its own keeps what it says, so `"false"` leaves one route out
and `"true"` asks for one route alone. Without it the three headers reach the backend as the client
sent them, and an HTTPS listener adds its own `X-Forwarded-Proto` and `X-Forwarded-Host` beside them.

- The address written is the one the loxilb-ingress pod sees the connection from. Behind the gateways in
  front of it that is a gateway's or a node's address, not the client's: the header says that the
  client's own value is gone, and does not say who the client is.
- A loxilb-ingress built on 2026-12-15 or later reads the annotation, and earlier ones pass it by. Each
  pod lists what it reads in its `loxilb.io/ingress-features` annotation, which
  `manifest/gateway-api/loxilb-ingress-deploy.yml` sets. kube-loxilb writes a Gateway's annotation only
  while every loxilb-ingress pod lists `forwarded-for`; until then the route's status says that it is not
  applied, and which pods do not list it.
- It is applied through loxilb-ingress only. On a listener served by direct rules it is not, and the
  route's status says so.

### Inference Extension (InferencePool)

Start with `--inferenceExtension` (which needs `--gatewayAPI`) to serve
[Gateway API Inference Extension](https://gateway-api-inference-extension.sigs.k8s.io/) pools.
An `InferencePool` referenced from an HTTPRoute becomes a LoadBalancer Service selecting the pool's
pods, which loxilb then programs as an inference rule:

```yaml
apiVersion: inference.networking.k8s.io/v1
kind: InferencePool
metadata:
  name: vllm-qwen3
  namespace: llm
  annotations:
    loxilb.io/epselect: "chwbl"           # prefix-cache aware endpoint selection
    loxilb.io/model-name: "qwen3-32b"
spec:
  selector:
    matchLabels:
      app: vllm-qwen3
  targetPorts:
    - number: 8000
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: llm-route
  namespace: llm
spec:
  parentRefs:
    - name: inference-gw
  rules:
    - backendRefs:
        - group: inference.networking.k8s.io
          kind: InferencePool
          name: vllm-qwen3
```

The generated Service is named `<pool>-inference`, carries the pool's and the route's `loxilb.io/*`
annotations, and always gets `loxilb.io/lbmode: fullproxy` (unless the pool sets a mode itself) and
`loxilb.io/usepodnetwork: "yes"` - inference routing chooses between individual model server pods,
which node-address endpoints cannot express.

Install the Inference Extension CRDs separately; kube-loxilb waits for
`inferencepools.inference.networking.k8s.io` and does nothing until it exists. Pools that omit
`endpointPickerRef` need the **v1.6.0** CRDs or later - v1.5.0 and earlier make the field required.

**For the full picture - what happens to `endpointPickerRef`, how the pool interacts with the
Gateway's own listener, every annotation a pool can carry, and the same setup written as a plain
Kubernetes Service - see the [Inference gateway guide](INFERENCE_GATEWAY.md).**

## How to use kube-loxilb CRDs ?   

Kube-loxilb provides various Custom Resource Definition (CRD) to facilicate its operations:

1. Generic config CRDS. More info [here](https://github.com/loxilb-io/loxilbdocs/blob/main/docs/kube-loxilb-url-crds.md)
2. BGP config CRDS. More info [here](https://github.com/loxilb-io/loxilbdocs/blob/main/docs/k8s_bgp_policy_crd.md)
