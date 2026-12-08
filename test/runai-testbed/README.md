# runai-testbed — a cluster to install Run:ai on, behind a loxilb Gateway

Run:ai in its Gateway API mode makes HTTPRoutes for a Gateway its user has made.
[test/e2e-inference-gwapi](../e2e-inference-gwapi/README.md) checks kube-loxilb against routes
of the shapes Run:ai makes (its D19). This testbed is for the step after: a cluster of the
Kubernetes version Run:ai supports, with that Gateway served by kube-loxilb and loxilb-ingress,
where Run:ai's own installer is run.

It does not replace Kourier. Knative is installed as Run:ai installs it, behind the Gateway.

## Topology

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

loxilb runs as a container beside the nodes on one docker network, as in the other testbed. A
request goes client → `rai-llb1` (onearm) → a node's NodePort → kube-proxy → a loxilb-ingress pod,
which ends TLS → the Service's pod. loxilb-ingress has a pod on each worker.

The cluster is Kind's rather than k3d's because Run:ai 3.0 supports upstream Kubernetes 1.35 to
1.37 and does not list k3s; the node image and the five nodes are what Run:ai's own
`local-dev.sh` uses. There is no Ingress controller and no MetalLB: the only way in is the
Gateway's address.

| | |
|---|---|
| Control plane and cluster domain | `runai.loxilb.test` |
| Workloads | `*.runai.loxilb.test` |
| Inference | `*.runai-inference.runai.loxilb.test` |
| Gateway | `runai/runai-gw`, class `loxilb-gc`, three HTTPS listeners on 443 |
| Listener certificates | `runai-cluster-domain-tls-secret`, `runai-cluster-domain-star-tls-secret`, `runai-cluster-inference-tls-secret`, of a CA in `_work/certs` |

## Beside the other testbed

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

## Requirements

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

The host needs room: Run:ai's documents ask for 20 cores, 32 GB of memory and 160 GB of disk for
the control plane and the cluster together. The installer only warns when nodes have less.

## Run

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

## What smoke.sh checks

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

## Installing Run:ai

`install-runai.sh` writes `_work/runai/config.yaml` and runs `runai-installer` with it: the control
plane and the cluster on the one cluster, a simulated GPU operator (no GPU is needed), Prometheus
and Knative, `externalConnection.type: gatewayApi` naming the Gateway, and Run:ai's Ingresses off
in both charts.

Images come from `nvcr.io`, `docker.io`, `quay.io`, `registry.k8s.io` and `ghcr.io`. Each node
pulls its own.

Three things in the configuration follow from how the installer and loxilb work:

- The cluster's certificate is the one `config.sh` puts in `runai-cluster-domain-tls-secret`. The
  installer writes that Secret again from `cluster.tls`; with another certificate, the listener's
  would change in the middle of the install.
- `caChainPath` is in each `tls` block. A component with a `tls` block of its own is not given the
  top-level one's.
- The cluster chart's hooks keep the chart's CPU limit of 100m, which needs a loxilb-ingress image
  of 2026-12-08 or later. Earlier images are built on loxilb-inference-gateway v0.9.9.2 or before,
  which gives a TLS handshake ten tries of 100 ms and then drops the connection. The pre-install
  hook's client is Go in FIPS mode: it sends a key share loxilb's TLS does not know, is asked for
  another, and under 100m of CPU finishes the handshake too late. Its one request to the control
  plane then fails and the chart's install with it, every time. From 2026-12-08 the image is built
  on a gateway that gives a handshake 10 s.

  `config.sh` takes the host's copy of the image when it has one: `docker pull` it again first when
  that copy is older. `install-runai.sh install` reads the gateway's version from a loxilb-ingress
  pod and stops before the install when it is too old. On such an image the hooks pass with more
  CPU (`helmHooksHandler.resources.limits.cpu`):

  ```bash
  RUNAI_HOOK_CPU=500m ./install-runai.sh install
  ```

The installer waits, from the host, for the control plane to answer at `https://runai.loxilb.test`.
That request goes through the Gateway, so the install does not get past the control plane unless
its route is served.

## Reaching it

| From | How |
|---|---|
| the host | `curl --cacert _work/certs/ca.crt https://runai.loxilb.test/` |
| a browser elsewhere | `ssh -D 1080 <host>`, then Chrome with `--proxy-server="socks5://127.0.0.1:1080"`; import `_work/certs/ca.crt`. Names are resolved on the host |
| a pod | the same URLs; the cluster's CoreDNS forwards `loxilb.test` to `rai-dns` |

Run:ai's UI supports Chrome only. The CA is kept by `rmconfig.sh`, so a browser that imported it
trusts the next testbed too; `rmconfig.sh --all` removes it.
