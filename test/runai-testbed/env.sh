# Shared by config.sh, smoke.sh, install-runai.sh, dns.sh and rmconfig.sh.
# Sourced, not run.
#
# Everything here can be overridden from the environment. The names and the
# addresses are apart from test/e2e-inference-gwapi's, so that both testbeds
# can be up on one host at once.
RAI_HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$RAI_HERE/../.." && pwd)"
WORK="${WORK:-$RAI_HERE/_work}"
# kind, kubectl and runai-installer are fetched here: the host's own kubectl
# belongs to the other testbeds and is too old for this cluster.
BIN="$WORK/bin"
CERTS="$WORK/certs"
PATH="$BIN:$PATH"

CLUSTER="${CLUSTER:-rai}"
NET="${NET:-rai-net}"
# RFC 2544's benchmarking range, so that no public range is hidden from the
# host. 12.12.12.0/24 and 13.13.13.0/24 are the other testbeds'.
NET_SUBNET="${NET_SUBNET:-198.18.100.0/24}"
# Docker's own address on the network: the host's.
NET_GATEWAY="${NET_GATEWAY:-198.18.100.254}"
# Containers without a fixed address - the Kind nodes, which cannot be given
# one - get theirs from here, away from the fixed ones below.
NET_RANGE="${NET_RANGE:-198.18.100.128/25}"
# A name of its own for the bridge: the host's resolver is pointed at it.
NET_BRIDGE="${NET_BRIDGE:-br-rai}"
export KUBECONFIG="${KUBECONFIG_RAI:-$WORK/kubeconfig}"

LLB_NAME="${LLB_NAME:-rai-llb1}"
LLB_ADDR="${LLB_ADDR:-198.18.100.1}"
DNS_NAME="${DNS_NAME:-rai-dns}"
DNS_ADDR="${DNS_ADDR:-198.18.100.53}"
# The Gateway's address is loxilb's own, as in the other testbed: the container
# answers ARP for it without anything more.
VIP="${VIP:-$LLB_ADDR}"
VIP_POOL="${VIP_POOL:-defaultPool=$VIP/32}"
POD_CIDR="${POD_CIDR:-10.244.0.0/16}"
SVC_CIDR="${SVC_CIDR:-10.96.0.0/16}"

# What Run:ai's own local-dev.sh pins, and a kubectl of the cluster's version.
KIND_VERSION="${KIND_VERSION:-v0.33.0}"
KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
KUBECTL_VERSION="${KUBECTL_VERSION:-v1.37.0}"
WORKERS="${WORKERS:-4}"

LLB_IMAGE="${LLB_IMAGE:-ghcr.io/loxilb-io/loxilb-inference-gateway:v0.9.9.2}"
LOXILB_INGRESS_IMAGE="${LOXILB_INGRESS_IMAGE:-ghcr.io/loxilb-io/loxilb-ingress:latest}"
NETTEST_IMAGE="${NETTEST_IMAGE:-ghcr.io/loxilb-io/nettest:latest}"
# rai-dns runs the CoreDNS the cluster does, unless one is named.
DNS_IMAGE="${DNS_IMAGE:-}"
# kube-loxilb is built from this commit, unless KLB_IMAGE names an image.
KLB_REV="${KLB_REV:-HEAD}"
GWAPI_VERSION="${GWAPI_VERSION:-v1.5.1}"

# Every name under DNS_ZONE is the Gateway's. .test is reserved, so none of
# them exists anywhere else.
DNS_ZONE="${DNS_ZONE:-loxilb.test}"
# The control plane's domain, and the cluster's: one, as both are in a cluster.
DOMAIN="${DOMAIN:-runai.loxilb.test}"
# Run:ai's document writes the inference listener as
# *.runai-inference.<CLUSTER_DOMAIN> and gives runai-inference.mycorp.local
# beside runai.mycorp.local as its example. This is the first, where the two
# wildcards overlap; INFER_DOMAIN=runai-inference.loxilb.test is the second.
INFER_DOMAIN="${INFER_DOMAIN:-runai-inference.$DOMAIN}"

GW_NAME="${GW_NAME:-runai-gw}"
GW_NS="${GW_NS:-runai}"
GW_CLASS="${GW_CLASS:-loxilb-gc}"

RUNAI_VERSION="${RUNAI_VERSION:-3.0.26}"
RUNAI_CLUSTER_NAME="${RUNAI_CLUSTER_NAME:-rai}"

say() { echo "### $*"; }
die() { echo "!!! $*"; exit 1; }
poll() { local i t=$1; shift; for ((i = 0; i < t; i++)); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }

rest() { echo "http://$1:11111/netlox/v1"; }
# Images are tagged by commit as the other testbed tags them, so one built
# there is reused here.
klb_tag() { echo "e2e-$(git -C "$REPO" rev-parse --short=7 "$1")"; }
klb_image() { echo "${KLB_IMAGE:-ghcr.io/loxilb-io/kube-loxilb:$(klb_tag "$1")}"; }

nodes() { kind get nodes --name "$CLUSTER" 2>/dev/null | sort; }
node_addr() {
  docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$1" 2>/dev/null
}
cluster_exists() { docker ps -aq --filter "label=io.x-k8s.kind.cluster=$CLUSTER" | grep -q .; }

# wait_rest <address> - until loxilb answers on its REST port.
wait_rest() {
  local i
  for ((i = 0; i < 90; i++)); do
    curl -sf --max-time 2 "$(rest "$1")/version" >/dev/null 2>&1 && return 0
    sleep 1
  done
  echo "loxilb at $1 did not answer on 11111 in 90s"
  return 1
}

# in_netns <container> <cmd...> - run a host command in a container's netns.
in_netns() {
  local pid
  pid="$(docker inspect -f '{{.State.Pid}}' "$1")" || return 1
  shift
  sudo -n nsenter -t "$pid" -n "$@"
}

# The host asks rai-dns for the names under DNS_ZONE and nothing else. The
# setting is the bridge's: it goes with the network, and a restart of
# systemd-resolved drops it (dns.sh on puts it back).
host_dns_on() {
  sudo -n resolvectl dns "$NET_BRIDGE" "$DNS_ADDR" &&
    sudo -n resolvectl domain "$NET_BRIDGE" "~$DNS_ZONE" &&
    sudo -n resolvectl default-route "$NET_BRIDGE" false
}
host_dns_off() { sudo -n resolvectl revert "$NET_BRIDGE" >/dev/null 2>&1; }
# host_resolves <name> - whether the host resolves name to the Gateway's address.
host_resolves() { [[ "$(getent ahostsv4 "$1" | awk 'NR==1{print $1}')" == "$VIP" ]]; }

# gateway_ready - the Gateway is accepted and programmed, and so is each of its
# three listeners: what Run:ai's installer asks of it before it installs.
gateway_ready() {
  kubectl -n "$GW_NS" get gateway "$GW_NAME" -o json 2>/dev/null | jq -e '
    ([.status.conditions[]? | select(.type == "Accepted" or .type == "Programmed") | .status]
       | length == 2 and all(. == "True")) and
    ([.status.listeners[]? | .conditions[]? | select(.type == "Programmed") | .status]
       | length == 3 and all(. == "True"))' >/dev/null
}
