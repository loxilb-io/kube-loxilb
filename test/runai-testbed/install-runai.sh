#!/bin/bash
# Install Run:ai on the testbed with its own installer, pointed at the Gateway.
#
#   ./install-runai.sh              # the installer's preflight checks; changes nothing
#   ./install-runai.sh dry-run      # its plan, without applying it
#   ./install-runai.sh install      # install; the installer asks before it changes anything
#   ./install-runai.sh install -y   # install without asking
#
# Arguments after the first go to runai-installer: --output text,
# --step-timeout 15m, --execution-timeout 2h.
#
# The control plane and the cluster go on the one cluster, with a simulated
# GPU operator, Prometheus and Knative. No Ingress controller is here and
# Run:ai's Ingresses are off from the start: its routes are HTTPRoutes of the
# Gateway only.
set -u
source "$(dirname "$0")/env.sh"
RUNAI="$WORK/runai"
CFG="$RUNAI/config.yaml"
mkdir -p "$RUNAI/logs" "$BIN"

MODE="${1:-preflight}"
[[ $# -gt 0 ]] && shift
case "$MODE" in
  preflight) FLAG=(--preflight-only) ;;
  dry-run) FLAG=(--dry-run) ;;
  install) FLAG=() ;;
  *) die "usage: $0 [preflight|dry-run|install] [runai-installer arguments]" ;;
esac

case "$(uname -m)" in x86_64) ARCH=amd64 ;; aarch64 | arm64) ARCH=arm64 ;; *) die "no installer for $(uname -m)" ;; esac
INSTALLER="$BIN/runai-installer"
REL="https://github.com/dsx-ai-factory/run-ai/releases/download/$RUNAI_VERSION"
if [[ ! -x "$INSTALLER" || ! -f "$BIN/.runai-installer-$RUNAI_VERSION" ]]; then
  say "runai-installer $RUNAI_VERSION"
  sum="$(curl -fsSL --retry 3 "$REL/runai-installer-SHA256SUMS" | awk -v f="runai-installer-linux-$ARCH" '$2 == f {print $1}')"
  [[ ${#sum} -eq 64 ]] || die "no checksum of runai-installer-linux-$ARCH at $REL"
  curl -fsSL --retry 3 -o "$INSTALLER.tmp" "$REL/runai-installer-linux-$ARCH" || die "cannot fetch the installer"
  echo "$sum  $INSTALLER.tmp" | sha256sum -c --status || { rm -f "$INSTALLER.tmp"; die "the installer is not what its checksum names"; }
  rm -f "$BIN"/.runai-installer-*
  chmod +x "$INSTALLER.tmp" && mv "$INSTALLER.tmp" "$INSTALLER" && touch "$BIN/.runai-installer-$RUNAI_VERSION"
fi

gateway_ready || die "the Gateway is not ready: ./config.sh"
# The installer waits, from here, for the control plane to answer at its name.
host_resolves "$DOMAIN" || die "the host does not resolve $DOMAIN to $VIP: ./dns.sh on"
[[ -z "$(kubectl get namespace -o name 2>/dev/null | grep rai-smoke)" ]] ||
  die "the smoke check's routes are up and would take the control plane's host: ./smoke.sh clean"

# The chart's hooks run with a CPU limit of 100m, which is left as it is.
# Their client is Go in FIPS mode, which offers a key share loxilb's TLS does
# not take, is asked for another, and under that limit takes over half a
# second to finish the handshake. loxilb up to v0.9.9.2 gives a handshake ten
# tries of 100 ms (proxy_ssl_accept in loxilb-ebpf's sockproxy_http.c) and
# then drops the connection, so the pre-install hook's one request to the
# control plane fails and the cluster chart with it. From its build
# v0.9.9.2-25 (its #628 and #629) the gateway gives a handshake 10 s, and
# loxilb-ingress images are built on such a gateway since 2026-12-08.
#
# An install onto an older gateway is stopped here rather than left to fail
# at the hook. RUNAI_HOOK_CPU=500m gives the hooks the CPU to pass on one.
RUNAI_HOOK_CPU="${RUNAI_HOOK_CPU:-chart}"
if [[ "$MODE" == install && "$RUNAI_HOOK_CPU" == chart ]]; then
  GW_VERSION="$(kubectl -n kube-system exec ds/loxilb-ingress -- curl -s --max-time 5 http://127.0.0.1:11111/netlox/v1/version 2>/dev/null |
    jq -r '.version // empty' 2>/dev/null)"
  # sort -V puts a release before the builds that follow it: v0.9.9.2,
  # v0.9.9.2-25-g0c14d7fb, v0.9.9.3.
  [[ -n "$GW_VERSION" ]] || die "cannot read the gateway's version from a loxilb-ingress pod"
  [[ "$(printf '%s\n' v0.9.9.2-25 "$GW_VERSION" | sort -V | head -n 1)" == v0.9.9.2-25 ]] ||
    die "loxilb-ingress is built on gateway $GW_VERSION, which drops the hooks' TLS handshake: take an image of 2026-12-08 or later (docker pull $LOXILB_INGRESS_IMAGE, then ./rmconfig.sh and ./config.sh), or RUNAI_HOOK_CPU=500m"
fi
HOOK_CPU_VALUE=""
[[ "$RUNAI_HOOK_CPU" == chart ]] || HOOK_CPU_VALUE="    helmHooksHandler.resources.limits.cpu: $RUNAI_HOOK_CPU"

# caChainPath is in each tls block: a component with a block of its own is not
# given the top-level one's. The network operator is named to be skipped:
# Run:ai's reference gives install as a prerequisite's default, and this is
# not an RDMA cluster.
# The cluster's certificate is the one config.sh put in
# runai-cluster-domain-tls-secret, which the installer writes again from here.
cat > "$CFG" <<EOF
install:
  mode: full_installation
  connectivity: connected

registry:
  type: ngc

controlPlane:
  enabled: true
  version: "$RUNAI_VERSION"
  domain: $DOMAIN
  tls:
    certPath: $CERTS/cp.crt
    keyPath: $CERTS/cp.key
    caChainPath: $CERTS/ca.crt
  customHelmValues:
    global.ingress.enabled: false

cluster:
  enabled: true
  version: "$RUNAI_VERSION"
  name: $RUNAI_CLUSTER_NAME
  workloadRouting: host
  tls:
    certPath: $CERTS/cluster.crt
    keyPath: $CERTS/cluster.key
    caChainPath: $CERTS/ca.crt
  inference:
    wildcardDomain: "*.$INFER_DOMAIN"
  customHelmValues:
    clusterConfig.global.ingress.enabled: false
$HOOK_CPU_VALUE

prerequisites:
  gpuOperator:
    mode: install
    type: fake
  prometheus:
    mode: install
  networkOperator:
    mode: skip

features:
  knative:
    mode: install

externalConnection:
  type: gatewayApi
  gatewayApi:
    name: $GW_NAME
    namespace: $GW_NS
EOF

say "runai-installer $RUNAI_VERSION: $MODE ($CFG)"
"$INSTALLER" install --config "$CFG" --kubeconfig "$KUBECONFIG" --logs-dir "$RUNAI/logs" \
  --status-file "$RUNAI/status-$MODE.json" "${FLAG[@]}" "$@"
rc=$?
echo "### exit $rc; logs in $RUNAI/logs, summary in $RUNAI/status-$MODE.json"
exit $rc
