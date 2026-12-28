# runai-testbed — Run:ai behind a loxilb Gateway

Run:ai in its Gateway API mode makes HTTPRoutes for a Gateway its user has made. What is here
makes that Gateway, served by loxilb, kube-loxilb and loxilb-ingress, and runs Run:ai's own
installer pointed at it.

| | Scripts | For |
|---|---|---|
| [A cluster that exists](#deploying-on-a-cluster-that-exists) | `install.sh` | deploying: the way to use this |
| [Option: a Kind testbed](#option-a-kind-testbed-for-internal-tests) | `config.sh`, `smoke.sh`, `install-runai.sh`, `rmconfig.sh` | internal tests of a kube-loxilb commit, on one host, without GPUs |

Neither replaces Kourier. Knative is installed as Run:ai installs it, behind the Gateway.

## What is deployed

The same in both:

| | |
|---|---|
| Gateway | `runai/runai-gw`, class `loxilb-gc`, three HTTPS listeners on 443, `loxilb.io/lbmode: onearm` |
| Control plane and cluster domain | `DOMAIN` (listener `https-cluster-domain`) |
| Workloads | `*.DOMAIN` (listener `https-workloads`) |
| Inference | `*.runai-inference.DOMAIN` (listener `https-inference`) |
| Listener certificates | `runai-cluster-domain-tls-secret`, `runai-cluster-domain-star-tls-secret`, `runai-cluster-inference-tls-secret` |
| loxilb | `ghcr.io/loxilb-io/loxilb-inference-gateway`, the Gateway's address on 443 |
| kube-loxilb | `--gatewayAPI`; neither the Inference Extension nor direct routes are on |
| loxilb-ingress | a DaemonSet, which ends TLS |
| Run:ai | 3.0.26 with `runai-installer`: control plane and cluster on the one cluster, `externalConnection.type: gatewayApi`, Run:ai's Ingresses off in both charts |

A request goes client → loxilb (onearm) → a node's NodePort → kube-proxy → a loxilb-ingress pod,
which ends TLS → the Service's pod.

## Deploying on a cluster that exists

`install.sh` is one entry point. It looks at the cluster, says what it would do, asks once, and
does it in five stages. A stage that finds its work done leaves it, so a run that failed is run
again.

### Requirements

- A Linux host of the nodes' architecture, with `kubectl`, `jq`, `curl`, `openssl` and
  `sha256sum`. The installer's binary is chosen by this host's `uname -m`, also when it is run
  in a pod.
- A kubeconfig of a cluster administrator (`KUBECONFIG`, or `~/.kube/config`): CRDs, a
  GatewayClass and cluster-wide roles are made.
- Kubernetes 1.35 to 1.37, which is what Run:ai 3.0 lists. Another version is warned about, not
  refused.
- An address for the Gateway, `VIP`, that loxilb answers for. Without `LOXI_URL`, a kube-loxilb
  deployed here is pointed at `http://VIP:11111`, so `VIP` is then the address of the node
  loxilb runs on.
- Names: `DOMAIN`, `*.DOMAIN` and `*.runai-inference.DOMAIN` resolve to `VIP`, for pods and for
  wherever the installer runs. `DNS_MODE=coredns` does it for pods only.
- The nodes pull from `nvcr.io`, `docker.io`, `quay.io`, `registry.k8s.io` and `ghcr.io`. The
  installer is fetched from `github.com`, checked against its published checksum.
- A default StorageClass: the control plane asks for volumes. Its absence is warned about.
- Room: Run:ai's documents ask for 20 cores, 32 GB of memory and 160 GB of disk for the control
  plane and the cluster together.

### Procedure

```bash
cp install.env.example install.env    # set VIP and DOMAIN; the rest have defaults
```

```bash
./install.sh --check                  # stage 1 only: what is there, what would be done; changes nothing on the cluster
```

```bash
./install.sh                          # the same list, "go on?", then stages 2 to 5
```

```bash
./install.sh --verify                 # stage 5 again, at any time
```

`./install.sh --yes` does not ask. `--mode install` or `--mode attach` names the mode rather
than leaving it to be found. `CONFIG=<file>` names another settings file. A value in the
environment wins over the file's.

What `install.sh` makes on the host is in `_install` (or `$WORK`): the CA and the certificates in
`_install/certs`, the manifests it applied, the Corefile it replaced, and the installer's output
in `_install/runai`. `_install` and `install.env` are not committed.

### Settings

| | Default | |
|---|---|---|
| `VIP` | none | the Gateway's address |
| `DOMAIN` | none | Run:ai's domain |
| `INFER_DOMAIN` | `runai-inference.$DOMAIN` | the inference listener is `*.` this |
| `LOXI_URL` | none | a loxilb that is running. Without it `kube-system/loxilb-lb` is used, or deployed |
| `LLB_IMAGE`, `KLB_IMAGE`, `LOXILB_INGRESS_IMAGE` | `loxilb-inference-gateway:v0.9.9.2`, `kube-loxilb:latest`, `loxilb-ingress:latest` | used only for what is deployed here |
| `VIP_POOL` | `defaultPool=$VIP/32` | kube-loxilb's `--cidrPools` |
| `GW_NAME`, `GW_NS`, `GW_CLASS`, `GW_LBMODE` | `runai-gw`, `runai`, `loxilb-gc`, `onearm` | |
| `TLS_MODE` | `selfsigned` | `selfsigned`: a CA and certificates are made in `CERTS`. `files`: `ca.crt` and `cp`, `cluster`, `star`, `inference` `.crt` and `.key` are in `CERTS` already |
| `DNS_MODE` | `none` | `none`: the names are in a DNS the cluster and the clients use. `coredns`: a block that answers every name under `DNS_ZONE` with `VIP` is put in the cluster's CoreDNS |
| `RUN_FROM` | `auto` | where the installer and the checks run: `host`, `pod`, or `auto` — the host if it resolves `DOMAIN` to `VIP` and reaches it, a pod if not |
| `RUNAI_NODES` | empty | nodes Run:ai is kept to, separated by spaces |
| `GPU_OPERATOR_MODE`, `PROMETHEUS_MODE`, `KNATIVE_MODE` | `auto` | `auto`: skipped when its CRD is there, installed when not. `GPU_OPERATOR_TYPE=fake` for a cluster without GPUs |
| `RUNAI_VERSION`, `RUNAI_CLUSTER_NAME` | `3.0.26`, `cluster1` | |
| `RUNAI_HOOK_CPU` | `500m` | the CPU limit of the chart's hooks; see [The installer's configuration](#the-installers-configuration) |
| `RUNAI_STEP_TIMEOUT` | `15m` | the installer's `--step-timeout` |

### The stages

| | | |
|---|---|---|
| 1 | check | Tools, the cluster's version, whether Run:ai is there, and for each of loxilb, kube-loxilb, loxilb-ingress, the Gateway API CRDs and the Gateway whether it is there. Changes nothing |
| 2 | loxilb | The Gateway API CRDs (v1.5.1), `kube-system/loxilb-lb` on the control-plane nodes, kube-loxilb, GatewayClass `loxilb-gc`, loxilb-ingress with a certificate of its own. Only what is missing: what is there is left as it is |
| 3 | gateway | The CoreDNS block (`DNS_MODE=coredns`), the CA and the certificates (`TLS_MODE=selfsigned`), namespace `runai`, the three listeners' Secrets, the Gateway; waits until it and its listeners are accepted and programmed. Then settles where requests are sent from |
| 4a | install | `runai-installer`: its preflight, then the install, with the configuration in `_install/runai/config.yaml` |
| 4b | attach | An installed Run:ai from its Ingresses to the Gateway. **Not written**: the run stops here |
| 5 | verify | The Gateway and its listeners; the routes of the Gateway accepted (the control plane's, the cluster API's, Knative's); `https://DOMAIN/` answers 200 with the certificate checked; the identity provider answers; the cluster's RunaiConfig is Available |

The mode is found by looking: `install` when the cluster has no RunaiConfig, `attach` when it
has one. A control plane without a cluster is an install that stopped, and is gone on with.

Things to know before a run:

- **A kube-loxilb that is there has to run with `--gatewayAPI`**, or stage 1 stops.
- **A Knative that is there and is not the installer's stops stage 1.** The installer wires
  Knative to the Gateway only when it installs it. `KNATIVE_MODE=install` after removing that
  one, or `KNATIVE_MODE=skip`, with which inference stays inside the cluster.
- **A node loxilb runs on does not reach an onearm address of its own.** Run from such a node,
  `RUN_FROM=auto` comes to `pod`: namespace `runai-loxilb-install`, a ServiceAccount bound to
  `cluster-admin`, and a pod `runner` (`ubuntu:24.04`) on a node that is not a control plane's.
  The installer is fetched and run there. The pod stays, for `--verify`; delete the namespace and
  the ClusterRoleBinding `runai-loxilb-install-runner` when it is no longer wanted.
- **`RUNAI_NODES`** gives the nodes Run:ai's roles (`runai-system`, `runai-gpu-worker`,
  `runai-cpu-worker`) and the two charts a node affinity that requires the system role. Two
  things the charts' values do not reach stay where the scheduler puts them:
  `runai/runai-cluster-gpu-fractioning` and Knative's Deployments.
- **`--mode attach` changes the cluster up to stage 3.** The Gateway is made beside the Ingress
  controller, Run:ai is untouched, and the run stops.

### Afterwards

Stage 5 prints where things are:

| | |
|---|---|
| Run:ai | `https://DOMAIN`, from wherever the names resolve to `VIP` |
| CA | `_install/certs/ca.crt` (`TLS_MODE=selfsigned`); import it into the browser. Run:ai's UI supports Chrome only |
| Account | the user in ConfigMap `runai-backend/runai-backend-tenants-manager` (`ADMIN_USERNAME`), its password in Secret `runai-backend/runai-backend-gen-tenants-manager` (`ADMIN_PASSWORD`) |

There is no script that takes it off. What `install.sh` itself put there, besides Run:ai: the
Gateway and its three Secrets, the GatewayClass, whatever of loxilb, kube-loxilb and
loxilb-ingress stage 1 listed as deployed, the CoreDNS block (what was there before is
`_install/Corefile.before`), the nodes' labels, and the `runner` pod's namespace and binding.

### What has been run

One run is on record: 2026-12-10, RKE2 v1.36.4 with two GPU nodes, Run:ai 3.0.26, `--yes` in
`install` mode, with `DNS_MODE=coredns`, `RUN_FROM=pod` and `RUNAI_NODES`. loxilb, kube-loxilb and
loxilb-ingress were there already. All five stages passed.

Not run:

- Stage 2 deploying loxilb, kube-loxilb or loxilb-ingress. The manifests are the repository's
  (`manifest/gateway-api`), with the image names replaced.
- `RUN_FROM=host`, `DNS_MODE=none`, `TLS_MODE=files`.
- `--mode attach` past stage 3, which is not written.

## Option: a Kind testbed, for internal tests

For checking a commit of kube-loxilb against Run:ai without a cluster or a GPU.
[test/e2e-inference-gwapi](../e2e-inference-gwapi/README.md) checks kube-loxilb against routes of
the shapes Run:ai makes (its D19). This is the step after: a cluster of the Kubernetes version
Run:ai supports, made here, with kube-loxilb built from the working repository, where Run:ai's
own installer is run with a simulated GPU operator.

It makes its own cluster and does not take one that exists.

### Topology

```
   rai-net 198.18.100.0/24 (docker network, bridge br-rai; the host is 198.18.100.254)
     │
     ├─ rai-llb1   198.18.100.1    loxilb, REST :11111
     │                             the Gateway's address, 198.18.100.1:443
     ├─ rai-dns    198.18.100.53   CoreDNS: every name under loxilb.test is the Gateway's
     │
     └─ Kind cluster "rai"         nodes from 198.18.100.128/25
          rai-control-plane
          rai-worker, rai-worker2, rai-worker3, rai-worker4
            pods 10.244.0.0/16, services 10.96.0.0/16
```

loxilb runs as a container beside the nodes on one docker network, as in the other testbed.
loxilb-ingress has a pod on each worker. `DOMAIN` is `runai.loxilb.test`, and the listeners'
certificates are of a CA in `_work/certs`.

The cluster is Kind's rather than k3d's because Run:ai 3.0 supports upstream Kubernetes 1.35 to
1.37 and does not list k3s; the node image and the five nodes are what Run:ai's own
`local-dev.sh` uses. There is no Ingress controller and no MetalLB: the only way in is the
Gateway's address.

### Beside the other testbed

Both can be up at once. Nothing is shared by name or address:

| | e2e-inference-gwapi | this |
|---|---|---|
| docker network | `e2e-net` 12.12.12.0/24 | `rai-net` 198.18.100.0/24 |
| loxilb | `igw1`, `igw2` | `rai-llb1` |
| other containers | `e2e-oidc`, `e2e-pg` | `rai-dns` |
| cluster | k3d `e2e-igw` | Kind `rai` |
| pods / services | 10.42.0.0/16 / 10.43.0.0/16 | 10.244.0.0/16 / 10.96.0.0/16 |
| kubeconfig | its `_work/kubeconfig` | this `_work/kubeconfig` |

Neither publishes a port on the host. What they do share is the host: its kernel, into which every
loxilb here and there loads its programs, its docker images, and its CPU, memory and disk.

### Requirements

`docker`, `git`, `curl`, `jq`, `openssl`, `python3` with `pyyaml`, a host on cgroup v2 with
`systemd-resolved`, and passwordless `sudo`. `kind`, a `kubectl` of the cluster's version and
`runai-installer` are fetched into `_work/bin`, checked against their published checksums; the
host's own are not used or changed.

`config.sh` changes three things on the host:

- It raises `fs.inotify.max_user_instances` (8192), `fs.inotify.max_user_watches` (524288),
  `kernel.keys.maxkeys` (800) and `kernel.keys.maxbytes` (200000) when they are lower. Five Kind
  nodes share the host's limits, and with Ubuntu's defaults some nodes do not come up. The values
  are not written to `/etc/sysctl.d`, so a reboot puts the old ones back.
- It points `systemd-resolved` at `rai-dns` for names under `loxilb.test`, on the bridge `br-rai`.
  Run:ai's installer on the host and Run:ai's services in the cluster both find the Gateway by
  name. The setting goes with the network; `./dns.sh on` puts it back after a restart of
  `systemd-resolved`.
- It makes the docker network, two containers and the Kind cluster's five.

The host needs the room Run:ai asks for, as above. The installer only warns when nodes have less.

### Run

```bash
./config.sh            # the testbed, up to the Gateway being accepted and programmed
./smoke.sh             # check it without Run:ai
./install-runai.sh     # Run:ai's installer: its preflight checks only
./install-runai.sh dry-run
./install-runai.sh install
./rmconfig.sh          # all of it down, Run:ai too
```

`config.sh` refuses to run while the cluster is up, because what is installed on it would go.

kube-loxilb is built from `KLB_REV` (default `HEAD`), under the tag the other testbed uses, so an
image built by either is reused by both; `KLB_IMAGE` names one that is already built. Everything
in `env.sh` can be set from the environment.

To use the cluster by hand:

```bash
source env.sh    # KUBECONFIG, and _work/bin first in PATH
kubectl get gateway -A
```

### What smoke.sh checks

Installing Run:ai brings everything in at once, so what is new in this testbed is checked first,
with echo backends behind routes of Run:ai's shapes: the control plane's, the cluster API's in the
Gateway's own namespace, Knative's wildcard host, and a workload's host.

- The Gateway, its listeners and the routes' status, and that each route's Ingress is in the
  Gateway's namespace with its listener's certificate.
- From the host, by name and with the certificate checked: each route reaches its backend, each
  host is given its own listener's certificate, and a hundred requests are all answered.
- Through each node's NodePort, past loxilb: that every node passes a request on.
- From a pod on each node, by name: the way Run:ai's services in the cluster reach its control
  plane.

It takes its routes down again, and refuses to run once Run:ai is installed. A failure here is the
testbed's or kube-loxilb's, not Run:ai's.

Whether the two testbeds disturb one another is checked by running the other's `run.sh` while
this one is up.

### Installing Run:ai

`install-runai.sh` writes `_work/runai/config.yaml` and runs `runai-installer` with it: the control
plane and the cluster on the one cluster, a simulated GPU operator (no GPU is needed), Prometheus
and Knative, `externalConnection.type: gatewayApi` naming the Gateway, and Run:ai's Ingresses off
in both charts. Each node pulls its own images.

The installer waits, from the host, for the control plane to answer at `https://runai.loxilb.test`.
That request goes through the Gateway, so the install does not get past the control plane unless
its route is served.

The hooks keep the chart's CPU limit here, so `install-runai.sh install` reads the gateway's
version from a loxilb-ingress pod and stops before the install when it is too old; see below.
`config.sh` takes the host's copy of the loxilb-ingress image when it has one: `docker pull` it
again first when that copy is older.

### Reaching it

| From | How |
|---|---|
| the host | `curl --cacert _work/certs/ca.crt https://runai.loxilb.test/` |
| a browser elsewhere | `ssh -D 1080 <host>`, then Chrome with `--proxy-server="socks5://127.0.0.1:1080"`; import `_work/certs/ca.crt`. Names are resolved on the host |
| a pod | the same URLs; the cluster's CoreDNS forwards `loxilb.test` to `rai-dns` |

The CA is kept by `rmconfig.sh`, so a browser that imported it trusts the next testbed too;
`rmconfig.sh --all` removes it, with the rest of `_work`. `_install` is not touched.

## The installer's configuration

Three things in the configuration both scripts write follow from how the installer and loxilb
work:

- The cluster's certificate is the one already in `runai-cluster-domain-tls-secret`. The
  installer writes that Secret again from `cluster.tls`; with another certificate, the listener's
  would change in the middle of the install.
- `caChainPath` is in each `tls` block. A component with a `tls` block of its own is not given the
  top-level one's.
- The cluster chart's hooks have a CPU limit of 100m, which needs a loxilb-ingress image of
  2026-12-08 or later. Earlier images are built on loxilb-inference-gateway v0.9.9.2 or before,
  which gives a TLS handshake ten tries of 100 ms and then drops the connection. The pre-install
  hook's client is Go in FIPS mode: it sends a key share loxilb's TLS does not know, is asked for
  another, and under 100m of CPU finishes the handshake too late. Its one request to the control
  plane then fails and the chart's install with it, every time. From 2026-12-08 the image is built
  on a gateway that gives a handshake 10 s.

  The hooks pass on an older image with more CPU (`helmHooksHandler.resources.limits.cpu`), which
  is what `RUNAI_HOOK_CPU` sets. The two scripts differ in its default:

  | | Default | |
  |---|---|---|
  | `install.sh` | `500m` | a loxilb-ingress that is there may be an older one. `RUNAI_HOOK_CPU=chart` leaves the chart's limit |
  | `install-runai.sh` | `chart` | the image is checked first. `RUNAI_HOOK_CPU=500m ./install-runai.sh install` on an older one |
