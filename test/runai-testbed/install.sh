#!/bin/bash
# Run:ai behind a loxilb Gateway, on a cluster that exists: one entry point.
#
#   ./install.sh                  # what it would do, then ask, then do it
#   ./install.sh --yes            # without asking
#   ./install.sh --check          # stage 1 only: changes nothing
#   ./install.sh --verify         # stage 5 only
#   ./install.sh --mode install   # Run:ai is not there: install it behind the Gateway
#   ./install.sh --mode attach    # Run:ai is there: move it behind the Gateway (stage 4b is not written)
#
# Settings come from install.env beside this file (or $CONFIG), and from the
# environment, which wins. VIP and DOMAIN are the two without a default.
# install.env.example lists them.
#
# What it makes on this host is in _install beside this file (or $WORK): the
# CA and the certificates, the manifests it applied, the installer's output.
# Not _work, which is the Kind testbed's and goes with rmconfig.sh --all.
#
# Stages. 2, 3 and 5 are the same in both modes; only 4 differs.
#   1  check     tools, the cluster, what is already there, the mode
#   2  loxilb    loxilb (unless there is one), kube-loxilb, loxilb-ingress
#   3  gateway   certificates, names, GatewayClass, Gateway, where requests are sent from
#   4a install   Run:ai's installer with externalConnection.type: gatewayApi
#   4b attach    an installed Run:ai from its Ingresses to the Gateway
#   5  verify    the Gateway, the routes, the control plane through the Gateway
#
# A stage that finds its work done leaves it, so a run that failed is run again.
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
CONFIG="${CONFIG:-$HERE/install.env}"
# The environment wins over the file: keep what is set, then read the file's
# lines as defaults.
if [[ -f "$CONFIG" ]]; then
  while IFS='=' read -r k v; do
    [[ "$k" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || continue
    [[ -n "${!k:-}" ]] || export "$k=$v"
  done < <(grep -v '^[[:space:]]*#' "$CONFIG")
fi

MODE=auto YES="" ONLY=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --mode) MODE="$2"; shift ;;
    --yes | -y) YES=1 ;;
    --check) ONLY=check ;;
    --verify) ONLY=verify ;;
    *) echo "usage: $0 [--mode auto|install|attach] [--yes] [--check|--verify]"; exit 2 ;;
  esac
  shift
done

WORK="${WORK:-$HERE/_install}"
BIN="$WORK/bin"
CERTS="${CERTS:-$WORK/certs}"
PATH="$BIN:$PATH"
mkdir -p "$WORK" "$BIN" "$CERTS"

VIP="${VIP:-}"
DOMAIN="${DOMAIN:-}"
INFER_DOMAIN="${INFER_DOMAIN:-runai-inference.$DOMAIN}"
GW_NAME="${GW_NAME:-runai-gw}"
GW_NS="${GW_NS:-runai}"
GW_CLASS="${GW_CLASS:-loxilb-gc}"
GW_LBMODE="${GW_LBMODE:-onearm}"
RUNAI_VERSION="${RUNAI_VERSION:-3.0.26}"
RUNAI_CLUSTER_NAME="${RUNAI_CLUSTER_NAME:-cluster1}"
RUNAI_HOOK_CPU="${RUNAI_HOOK_CPU:-500m}"

# loxilb: LOXI_URL names one that is running. Without it, the DaemonSet
# kube-system/loxilb-lb is looked for, and deployed if there is none.
LOXI_URL="${LOXI_URL:-}"
LLB_IMAGE="${LLB_IMAGE:-ghcr.io/loxilb-io/loxilb-inference-gateway:v0.9.9.2}"
KLB_IMAGE="${KLB_IMAGE:-ghcr.io/loxilb-io/kube-loxilb:latest}"
LOXILB_INGRESS_IMAGE="${LOXILB_INGRESS_IMAGE:-ghcr.io/loxilb-io/loxilb-ingress:latest}"
VIP_POOL="${VIP_POOL:-defaultPool=$VIP/32}"
GWAPI_VERSION="${GWAPI_VERSION:-v1.5.1}"
# The manifests are the repository's: beside this file in a checkout, fetched otherwise.
KLB_REF="${KLB_REF:-main}"
MANIFESTS="${MANIFESTS:-}"
[[ -n "$MANIFESTS" || ! -d "$HERE/../../manifest/gateway-api" ]] ||
  MANIFESTS="$(cd "$HERE/../../manifest/gateway-api" && pwd)"

# selfsigned: a CA and certificates made here. files: cp, cluster, star and
# inference (.crt and .key) and ca.crt are in $CERTS already.
TLS_MODE="${TLS_MODE:-selfsigned}"
# coredns: every name under DNS_ZONE is answered with VIP by the cluster's
# CoreDNS. none: the names are in a DNS that the cluster and the clients use.
DNS_MODE="${DNS_MODE:-none}"
DNS_ZONE="${DNS_ZONE:-$DOMAIN}"
# Where the installer and the checks are run from: host, pod, or auto - the
# host if it resolves DOMAIN to VIP and reaches it, a pod if not. A node that
# loxilb runs on does not reach an onearm address of its own.
RUN_FROM="${RUN_FROM:-auto}"
POD_NS="${POD_NS:-runai-loxilb-install}"
POD_IMAGE="${POD_IMAGE:-ubuntu:24.04}"
# Nodes Run:ai is kept to, by name and separated by spaces. Empty: any node.
# They are given Run:ai's node roles (system, GPU worker, CPU worker), and the
# two charts a node affinity that requires the system role.
RUNAI_NODES="${RUNAI_NODES:-}"
# auto: skip what is there, install what is not.
GPU_OPERATOR_MODE="${GPU_OPERATOR_MODE:-auto}"
GPU_OPERATOR_TYPE="${GPU_OPERATOR_TYPE:-}"
PROMETHEUS_MODE="${PROMETHEUS_MODE:-auto}"
KNATIVE_MODE="${KNATIVE_MODE:-auto}"

say() { echo "### $*"; }
note() { echo "    $*"; }
die() { echo "!!! $*"; exit 1; }
poll() { local i t=$1; shift; for ((i = 0; i < t; i++)); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }
have() { kubectl get "$@" >/dev/null 2>&1; }
confirm() {
  [[ -n "$YES" ]] && return 0
  local a
  read -r -p "$1 [y/N] " a
  [[ "$a" == y || "$a" == Y ]]
}

gateway_ready() {
  kubectl -n "$GW_NS" get gateway "$GW_NAME" -o json 2>/dev/null | jq -e '
    ([.status.conditions[]? | select(.type == "Accepted" or .type == "Programmed") | .status]
       | length == 2 and all(. == "True")) and
    ([.status.listeners[]? | .conditions[]? | select(.type == "Programmed") | .status]
       | length == 3 and all(. == "True"))' >/dev/null
}

# ---------------------------------------------------------------- 1. check
# Installed: the cluster's side is there. A control plane alone is an install
# that stopped halfway, and is gone on with.
runai_installed() { [[ -n "$(kubectl get runaiconfig -A -o name 2>/dev/null)" ]]; }

stage_check() {
  say "1. check"
  local tool
  for tool in kubectl jq curl openssl sha256sum; do
    command -v "$tool" >/dev/null 2>&1 || die "$tool is needed"
  done
  [[ -n "$VIP" ]] || die "VIP is not set: the Gateway's address"
  [[ -n "$DOMAIN" ]] || die "DOMAIN is not set: Run:ai's domain"
  kubectl version -o json >"$WORK/version.json" 2>/dev/null || die "the cluster does not answer (KUBECONFIG=${KUBECONFIG:-~/.kube/config})"
  local minor
  minor="$(jq -r '.serverVersion.minor' "$WORK/version.json" | tr -dc 0-9)"
  note "Kubernetes $(jq -r '.serverVersion.gitVersion' "$WORK/version.json")"
  ((minor >= 35 && minor <= 37)) || note "warning: Run:ai $RUNAI_VERSION lists Kubernetes 1.35 to 1.37"

  if [[ "$MODE" == auto ]]; then
    if runai_installed; then MODE=attach; else MODE=install; fi
    [[ "$MODE" != install ]] || ! have namespace runai-backend || note "a control plane without a cluster: an install that stopped is gone on with"
    note "mode: $MODE (found by looking; --mode names it)"
  else
    note "mode: $MODE"
    [[ "$MODE" == install || "$MODE" == attach ]] || die "--mode is auto, install or attach"
    [[ "$MODE" != install ]] || ! runai_installed || die "Run:ai is installed here: --mode attach"
    [[ "$MODE" != attach ]] || runai_installed || die "Run:ai is not installed here: --mode install"
  fi

  # loxilb
  if [[ -n "$LOXI_URL" ]]; then
    LLB=given
    note "loxilb: $LOXI_URL"
  elif have -n kube-system daemonset loxilb-lb; then
    LLB=found
    note "loxilb: kube-system/loxilb-lb is there and is left as it is"
  else
    LLB=deploy
    note "loxilb: none; kube-system/loxilb-lb is deployed on the control-plane nodes ($LLB_IMAGE)"
  fi
  # kube-loxilb
  if have -n kube-system deployment kube-loxilb; then
    KLB=found
    KLB_ARGS="$(kubectl -n kube-system get deploy kube-loxilb -o jsonpath='{.spec.template.spec.containers[0].args}')"
    note "kube-loxilb: there ($(kubectl -n kube-system get deploy kube-loxilb -o jsonpath='{.spec.template.spec.containers[0].image}')) and left as it is"
    grep -q -- '--gatewayAPI' <<<"$KLB_ARGS" || die "kube-loxilb runs without --gatewayAPI: it would not see the Gateway"
  else
    KLB=deploy
    [[ "$LLB" != found || -n "$LOXI_URL" ]] || LOXI_URL="http://$VIP:11111"
    note "kube-loxilb: none; deployed ($KLB_IMAGE, pool $VIP_POOL)"
  fi
  have -n kube-system daemonset loxilb-ingress && note "loxilb-ingress: there" ||
    note "loxilb-ingress: none; deployed ($LOXILB_INGRESS_IMAGE)"
  have crd gateways.gateway.networking.k8s.io && note "Gateway API CRDs: there" ||
    note "Gateway API CRDs: none; $GWAPI_VERSION is applied"
  if have -n "$GW_NS" gateway "$GW_NAME"; then
    note "Gateway $GW_NS/$GW_NAME: there"
  else
    note "Gateway $GW_NS/$GW_NAME: made at $VIP:443 for $DOMAIN, *.$DOMAIN, *.$INFER_DOMAIN"
  fi
  case "$TLS_MODE" in
    selfsigned) note "certificates: of a CA made in $CERTS" ;;
    files)
      local f
      for f in ca.crt cp.crt cp.key cluster.crt cluster.key star.crt star.key inference.crt inference.key; do
        [[ -f "$CERTS/$f" ]] || die "TLS_MODE=files and $CERTS/$f is missing"
      done
      note "certificates: the ones in $CERTS" ;;
    *) die "TLS_MODE is selfsigned or files" ;;
  esac
  case "$DNS_MODE" in
    none) note "names: not touched; $DOMAIN and the two wildcards have to resolve to $VIP" ;;
    coredns)
      COREDNS_CM="$(kubectl -n kube-system get cm -o name | grep -E '^configmap/(coredns|rke2-coredns-rke2-coredns)$' | head -1)"
      [[ -n "$COREDNS_CM" ]] || die "DNS_MODE=coredns and no CoreDNS ConfigMap is in kube-system"
      note "names: a block for $DNS_ZONE is put in kube-system/${COREDNS_CM#*/}" ;;
    *) die "DNS_MODE is none or coredns" ;;
  esac

  if [[ "$MODE" == install ]]; then
    if [[ "$GPU_OPERATOR_MODE" == auto ]]; then
      have crd clusterpolicies.nvidia.com && GPU_OPERATOR_MODE=skip || GPU_OPERATOR_MODE=install
    fi
    if [[ "$PROMETHEUS_MODE" == auto ]]; then
      have crd prometheuses.monitoring.coreos.com && PROMETHEUS_MODE=skip || PROMETHEUS_MODE=install
    fi
    if [[ "$KNATIVE_MODE" == auto ]]; then
      # With skip the installer makes neither Knative's route of the Gateway
      # nor its domain, and inference is not reachable from outside.
      # One the installer put there in a run that stopped is its own.
      ! have namespace knative-serving || have -n knative-serving knativeserving knative-serving || die "Knative is here already. The installer wires Knative to the Gateway only when it installs it (KNATIVE_MODE=install after removing this one), and with KNATIVE_MODE=skip inference stays inside the cluster. Name one."
      KNATIVE_MODE=install
    fi
    local n
    for n in $RUNAI_NODES; do have node "$n" || die "RUNAI_NODES: no node $n"; done
    [[ -z "$RUNAI_NODES" ]] || note "Run:ai is kept to: $RUNAI_NODES"
    note "Run:ai $RUNAI_VERSION: GPU operator $GPU_OPERATOR_MODE${GPU_OPERATOR_TYPE:+ ($GPU_OPERATOR_TYPE)}, Prometheus $PROMETHEUS_MODE, Knative $KNATIVE_MODE"
    kubectl get storageclass -o json | jq -e '[.items[] | select(.metadata.annotations["storageclass.kubernetes.io/is-default-class"] == "true")] | length > 0' >/dev/null ||
      note "warning: no default StorageClass; Run:ai's control plane asks for volumes"
  fi
}

# --------------------------------------------------------------- 2. loxilb
manifest() {
  if [[ -n "$MANIFESTS" ]]; then
    cat "$MANIFESTS/$1"
  else
    curl -fsSL --retry 3 "https://raw.githubusercontent.com/loxilb-io/kube-loxilb/$KLB_REF/manifest/gateway-api/$1"
  fi
}

stage_loxilb() {
  say "2. loxilb, kube-loxilb, loxilb-ingress"
  have crd gateways.gateway.networking.k8s.io ||
    kubectl apply -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GWAPI_VERSION/standard-install.yaml" >/dev/null || die "Gateway API CRDs"

  if [[ "$LLB" == deploy ]]; then
    manifest loxilb.yaml | sed -e "s|image: \"ghcr.io/loxilb-io/loxilb:latest\"|image: \"$LLB_IMAGE\"|" > "$WORK/loxilb.yaml" || die "loxilb manifest"
    kubectl apply -f "$WORK/loxilb.yaml" >/dev/null || die "loxilb"
    kubectl -n kube-system rollout status ds/loxilb-lb --timeout=300s >/dev/null || die "loxilb rollout"
    [[ -n "$LOXI_URL" ]] || LOXI_URL="http://$VIP:11111"
  fi

  if [[ "$KLB" == deploy ]]; then
    manifest kube-loxilb.yaml > "$WORK/kube-loxilb.src.yaml" || die "kube-loxilb manifest"
    kubectl apply -f "$WORK/kube-loxilb.src.yaml" >/dev/null || die "kube-loxilb"
    # The manifest's arguments are an example's. These are what a Gateway in
    # front of Run:ai needs.
    kubectl -n kube-system patch deploy kube-loxilb --type=json -p "$(jq -n --arg image "$KLB_IMAGE" \
      --arg url "--loxiURL=$LOXI_URL" --arg pool "--cidrPools=$VIP_POOL" '[
        {op: "replace", path: "/spec/template/spec/containers/0/image", value: $image},
        {op: "replace", path: "/spec/template/spec/containers/0/args", value: [$url, $pool, "--gatewayAPI", "--v=4"]}]')" >/dev/null || die "kube-loxilb arguments"
    kubectl -n kube-system rollout status deploy/kube-loxilb --timeout=180s >/dev/null || die "kube-loxilb rollout"
  fi

  kubectl apply -f - >/dev/null <<EOF || die "GatewayClass"
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: $GW_CLASS
spec:
  controllerName: loxilb.io/loxilb
EOF

  if ! have -n kube-system daemonset loxilb-ingress; then
    # loxilb-ingress's own certificate, for a name no listener has one for.
    [[ -f "$CERTS/ingress-default.crt" ]] ||
      openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=loxilb-ingress" \
        -keyout "$CERTS/ingress-default.key" -out "$CERTS/ingress-default.crt" >/dev/null 2>&1 || die "loxilb-ingress certificate"
    have -n kube-system secret loxilb-ssl ||
      kubectl -n kube-system create secret generic loxilb-ssl --from-file=server.crt="$CERTS/ingress-default.crt" \
        --from-file=server.key="$CERTS/ingress-default.key" >/dev/null || die "loxilb-ssl"
    manifest loxilb-ingress-deploy.yml |
      sed -e "s|image: \"ghcr.io/loxilb-io/loxilb-ingress:latest\"|image: \"$LOXILB_INGRESS_IMAGE\"|" > "$WORK/loxilb-ingress.yaml" || die "loxilb-ingress manifest"
    kubectl apply -f "$WORK/loxilb-ingress.yaml" >/dev/null || die "loxilb-ingress"
  fi
  kubectl -n kube-system rollout status ds/loxilb-ingress --timeout=300s >/dev/null || die "loxilb-ingress rollout"
}

# -------------------------------------------------------------- 3. gateway
mkcert() {
  local name=$1 san="" n
  shift
  for n in "$@"; do san+="${san:+,}DNS:$n"; done
  openssl req -newkey rsa:2048 -nodes -subj "/CN=$1" -keyout "$CERTS/$name.key" \
    -out "$CERTS/$name.csr" >/dev/null 2>&1 &&
    openssl x509 -req -in "$CERTS/$name.csr" -CA "$CERTS/ca.crt" -CAkey "$CERTS/ca.key" \
      -CAcreateserial -days 365 -out "$CERTS/$name.crt" -extfile <(printf '%s\n' \
        "subjectAltName=$san" "basicConstraints=CA:FALSE" \
        "keyUsage=digitalSignature,keyEncipherment" "extendedKeyUsage=serverAuth") >/dev/null 2>&1 &&
    rm -f "$CERTS/$name.csr"
}
tls_secret() {
  kubectl -n "$1" create secret tls "$2" --cert="$CERTS/$3.crt" --key="$CERTS/$3.key" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}

# at <command...> - run where the installer and the checks are run from.
at() {
  if [[ "$RUN_FROM" == pod ]]; then
    kubectl -n "$POD_NS" exec -i runner -- "$@"
  else
    "$@"
  fi
}
host_reaches() {
  [[ "$(getent ahostsv4 "$DOMAIN" | awk 'NR==1{print $1}')" == "$VIP" ]] || return 1
  # Any answer will do, a 404 of loxilb-ingress included: only whether a
  # connection to the address is made and TLS ends.
  curl -sk -o /dev/null --max-time 5 "https://$DOMAIN/"
}
# The pod is on a node loxilb is not on, with a kubeconfig of its own account.
runner_up() {
  kubectl apply -f - >/dev/null <<EOF || return 1
apiVersion: v1
kind: Namespace
metadata: {name: $POD_NS}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: runner, namespace: $POD_NS}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: $POD_NS-runner}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cluster-admin}
subjects: [{kind: ServiceAccount, name: runner, namespace: $POD_NS}]
---
apiVersion: v1
kind: Pod
metadata: {name: runner, namespace: $POD_NS, labels: {app: runner}}
spec:
  serviceAccountName: runner
  terminationGracePeriodSeconds: 2
  affinity:
    nodeAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        nodeSelectorTerms:
          - matchExpressions:
              - {key: node-role.kubernetes.io/control-plane, operator: DoesNotExist}
              - {key: node-role.kubernetes.io/master, operator: DoesNotExist}
$( [[ -z "$RUNAI_NODES" ]] || echo "              - {key: kubernetes.io/hostname, operator: In, values: [${RUNAI_NODES// /, }]}" )
  containers:
    - name: runner
      image: $POD_IMAGE
      command: ["sleep", "infinity"]
EOF
  kubectl -n "$POD_NS" wait --for=condition=Ready pod/runner --timeout=180s >/dev/null || return 1
  at sh -c 'command -v curl >/dev/null && [ -f /etc/ssl/certs/ca-certificates.crt ] ||
    (apt-get update -qq && apt-get install -y -qq ca-certificates curl >/dev/null)' || return 1
  at mkdir -p /work/certs /work/bin /work/logs || return 1
  at sh -c 'cat > /work/kubeconfig' <<'EOF'
apiVersion: v1
kind: Config
clusters:
  - name: in
    cluster:
      server: https://kubernetes.default.svc
      certificate-authority: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
users:
  - name: runner
    user: {tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token}
contexts:
  - name: in
    context: {cluster: in, user: runner}
current-context: in
EOF
}

stage_gateway() {
  say "3. the Gateway $GW_NS/$GW_NAME at $VIP:443"
  if [[ "$DNS_MODE" == coredns ]]; then
    local cm="${COREDNS_CM#*/}"
    kubectl -n kube-system get cm "$cm" -o jsonpath='{.data.Corefile}' > "$WORK/Corefile.cur" || die "the Corefile"
    if ! grep -q "^$DNS_ZONE:53" "$WORK/Corefile.cur"; then
      [[ -f "$WORK/Corefile.before" ]] || cp "$WORK/Corefile.cur" "$WORK/Corefile.before"
      { printf '%s:53 {\n    template IN A {\n        answer "{{ .Name }} 60 IN A %s"\n    }\n    template IN AAAA {\n        rcode NOERROR\n    }\n    errors\n}\n' "$DNS_ZONE" "$VIP"
        cat "$WORK/Corefile.cur"; } > "$WORK/Corefile.new"
      kubectl -n kube-system patch cm "$cm" --type=merge -p "$(jq -Rs '{data:{Corefile:.}}' "$WORK/Corefile.new")" >/dev/null || die "the Corefile"
      note "CoreDNS answers $DNS_ZONE with $VIP (what was there: $WORK/Corefile.before)"
    fi
  fi

  if [[ "$TLS_MODE" == selfsigned ]]; then
    if [[ ! -f "$CERTS/ca.crt" || ! -f "$CERTS/ca.key" ]]; then
      openssl req -x509 -newkey rsa:4096 -nodes -days 3650 -subj "/CN=runai-loxilb-ca" \
        -keyout "$CERTS/ca.key" -out "$CERTS/ca.crt" >/dev/null 2>&1 || die "the CA"
      rm -f "$CERTS/names"
    fi
    if [[ "$(cat "$CERTS/names" 2>/dev/null)" != "$DOMAIN $INFER_DOMAIN" ]]; then
      # cluster is the one the installer puts in runai-cluster-domain-tls-secret
      # itself: the listener's has to be the same, or it changes mid-install.
      mkcert cp "$DOMAIN" && mkcert cluster "$DOMAIN" "*.$DOMAIN" && mkcert star "*.$DOMAIN" &&
        mkcert inference "*.$INFER_DOMAIN" || die "certificates"
      echo "$DOMAIN $INFER_DOMAIN" > "$CERTS/names"
    fi
  fi

  kubectl create namespace "$GW_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null || die "namespace $GW_NS"
  # In attach mode Run:ai's own secrets are the listeners' and are left alone.
  if [[ "$MODE" == install ]]; then
    tls_secret "$GW_NS" runai-cluster-domain-tls-secret cluster &&
      tls_secret "$GW_NS" runai-cluster-domain-star-tls-secret star &&
      tls_secret "$GW_NS" runai-cluster-inference-tls-secret inference || die "the listeners' certificates"
  fi
  # allowedRoutes: all of Run:ai's routes but one are in other namespaces.
  # The address is loxilb's. onearm: with clients, loxilb and nodes on one
  # segment, answers go past loxilb unless its address is the source.
  cat > "$WORK/gateway.yaml" <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: $GW_NAME
  namespace: $GW_NS
  annotations: {loxilb.io/lbmode: $GW_LBMODE}
spec:
  gatewayClassName: $GW_CLASS
  addresses:
    - {type: IPAddress, value: $VIP}
  listeners:
    - name: https-cluster-domain
      protocol: HTTPS
      port: 443
      hostname: $DOMAIN
      tls:
        mode: Terminate
        certificateRefs: [{kind: Secret, name: runai-cluster-domain-tls-secret}]
      allowedRoutes: {namespaces: {from: All}}
    - name: https-workloads
      protocol: HTTPS
      port: 443
      hostname: "*.$DOMAIN"
      tls:
        mode: Terminate
        certificateRefs: [{kind: Secret, name: runai-cluster-domain-star-tls-secret}]
      allowedRoutes: {namespaces: {from: All}}
    - name: https-inference
      protocol: HTTPS
      port: 443
      hostname: "*.$INFER_DOMAIN"
      tls:
        mode: Terminate
        certificateRefs: [{kind: Secret, name: runai-cluster-inference-tls-secret}]
      allowedRoutes: {namespaces: {from: All}}
EOF
  kubectl apply -f "$WORK/gateway.yaml" >/dev/null || die "the Gateway"
  poll 180 gateway_ready || {
    kubectl -n "$GW_NS" get gateway "$GW_NAME" -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}{range .status.listeners[*]}{.name}: {range .conditions[*]}{.type}={.status} {end}{"\n"}{end}'
    die "the Gateway is not accepted and programmed"
  }
  note "accepted and programmed"

  if [[ "$RUN_FROM" == auto ]]; then
    if host_reaches; then RUN_FROM=host; else RUN_FROM=pod; fi
  fi
  if [[ "$RUN_FROM" == pod ]]; then
    runner_up || die "the pod requests are sent from ($POD_NS/runner)"
    [[ "$(at getent ahostsv4 "$DOMAIN" | awk 'NR==1{print $1}')" == "$VIP" ]] ||
      die "a pod does not resolve $DOMAIN to $VIP (DNS_MODE=$DNS_MODE)"
    at curl -sk -o /dev/null --max-time 5 "https://$DOMAIN/" || die "a pod does not reach $VIP:443"
  else
    host_reaches || die "this host does not resolve $DOMAIN to $VIP or does not reach it: RUN_FROM=pod"
  fi
  note "the installer and the checks run from: $RUN_FROM"
}

# ------------------------------------------------------------- 4a. install
stage_install() {
  say "4a. Run:ai $RUNAI_VERSION, with its installer"
  local arch installer rel fetch dir kc
  case "$(uname -m)" in x86_64) arch=amd64 ;; aarch64 | arm64) arch=arm64 ;; *) die "no installer for $(uname -m)" ;; esac
  # The pod is of the node's architecture, which is taken to be this host's.
  installer="$BIN/runai-installer"
  rel="https://github.com/dsx-ai-factory/run-ai/releases/download/$RUNAI_VERSION"
  # Fetched where it is run: a binary of this size does not always get
  # through kubectl cp.
  fetch='set -e; b="$1"; rel="$2"; f="runai-installer-linux-$3"; v="$4"
    [ -x "$b/runai-installer" ] && [ -f "$b/.runai-installer-$v" ] && exit 0
    mkdir -p "$b"
    sum="$(curl -fsSL --retry 3 "$rel/runai-installer-SHA256SUMS" | awk -v f="$f" "\$2 == f {print \$1}")"
    [ "${#sum}" -eq 64 ] || { echo "no checksum of $f at $rel"; exit 1; }
    curl -fsSL --retry 3 -o "$b/runai-installer.tmp" "$rel/$f"
    echo "$sum  $b/runai-installer.tmp" | sha256sum -c --status || { rm -f "$b/runai-installer.tmp"; echo "the installer is not what its checksum names"; exit 1; }
    rm -f "$b"/.runai-installer-*
    chmod +x "$b/runai-installer.tmp" && mv "$b/runai-installer.tmp" "$b/runai-installer" && touch "$b/.runai-installer-$v"'
  if [[ "$RUN_FROM" == pod ]]; then
    at bash -c "$fetch" fetch /work/bin "$rel" "$arch" "$RUNAI_VERSION" || die "the installer, in the pod"
  else
    bash -c "$fetch" fetch "$BIN" "$rel" "$arch" "$RUNAI_VERSION" || die "the installer"
  fi

  mkdir -p "$WORK/runai/logs"
  if [[ "$RUN_FROM" == pod ]]; then
    dir=/work kc=/work/kubeconfig
    local f
    for f in ca.crt cp.crt cp.key cluster.crt cluster.key; do
      kubectl -n "$POD_NS" cp "$CERTS/$f" "runner:/work/certs/$f" >/dev/null || die "$f into the pod"
    done
  else
    dir="$WORK/runai" kc="${KUBECONFIG:-$HOME/.kube/config}"
    mkdir -p "$dir/certs"
    cp "$CERTS"/{ca.crt,cp.crt,cp.key,cluster.crt,cluster.key} "$dir/certs/"
  fi

  # The chart's hooks have a CPU limit of 100m, under which their client (Go
  # in FIPS mode) ends a TLS handshake later than loxilb up to v0.9.9.2
  # waits. RUNAI_HOOK_CPU=chart leaves the chart's limit.
  local hook="" cpaff="" claff="" n
  [[ "$RUNAI_HOOK_CPU" == chart ]] || hook="    helmHooksHandler.resources.limits.cpu: $RUNAI_HOOK_CPU"
  if [[ -n "$RUNAI_NODES" ]]; then
    for n in $RUNAI_NODES; do
      kubectl label node "$n" --overwrite node-role.kubernetes.io/runai-system=true \
        node-role.kubernetes.io/runai-gpu-worker=true node-role.kubernetes.io/runai-cpu-worker=true >/dev/null || die "labels of $n"
    done
    local a="affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0]"
    cpaff="    global.$a.key: node-role.kubernetes.io/runai-system
    global.$a.operator: Exists"
    # global: the chart's own pods and hooks, and the scheduler's under it.
    # clusterConfig.global: what the operator makes. karta has its own.
    claff="$(for n in global clusterConfig.global karta; do
      printf '    %s.%s.key: node-role.kubernetes.io/runai-system\n    %s.%s.operator: Exists\n' "$n" "$a" "$n" "$a"; done)"
  fi
  cat > "$WORK/runai/config.yaml" <<EOF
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
    certPath: $dir/certs/cp.crt
    keyPath: $dir/certs/cp.key
    caChainPath: $dir/certs/ca.crt
  customHelmValues:
    global.ingress.enabled: false
$cpaff

cluster:
  enabled: true
  version: "$RUNAI_VERSION"
  name: $RUNAI_CLUSTER_NAME
  workloadRouting: host
  tls:
    certPath: $dir/certs/cluster.crt
    keyPath: $dir/certs/cluster.key
    caChainPath: $dir/certs/ca.crt
  inference:
    wildcardDomain: "*.$INFER_DOMAIN"
  customHelmValues:
    clusterConfig.global.ingress.enabled: false
$claff
$hook

prerequisites:
  gpuOperator:
    mode: $GPU_OPERATOR_MODE
${GPU_OPERATOR_TYPE:+    type: $GPU_OPERATOR_TYPE}
  prometheus:
    mode: $PROMETHEUS_MODE
  networkOperator:
    mode: skip

features:
  knative:
    mode: $KNATIVE_MODE

externalConnection:
  type: gatewayApi
  gatewayApi:
    name: $GW_NAME
    namespace: $GW_NS
EOF
  local run=("$installer")
  if [[ "$RUN_FROM" == pod ]]; then
    kubectl -n "$POD_NS" cp "$WORK/runai/config.yaml" runner:/work/config.yaml >/dev/null || die "the configuration into the pod"
    run=(kubectl -n "$POD_NS" exec -i runner -- /work/bin/runai-installer)
  else
    cp "$WORK/runai/config.yaml" "$dir/config.yaml" 2>/dev/null
  fi
  note "preflight"
  "${run[@]}" install --config "$dir/config.yaml" --kubeconfig "$kc" --logs-dir "$dir/logs" \
    --status-file "$dir/status-preflight.json" --preflight-only > "$WORK/runai/preflight.out" 2>&1 ||
    { tail -30 "$WORK/runai/preflight.out"; die "the installer's preflight - $WORK/runai/preflight.out"; }
  note "install (the installer's output: $WORK/runai/install.out)"
  "${run[@]}" install --config "$dir/config.yaml" --kubeconfig "$kc" --logs-dir "$dir/logs" \
    --status-file "$dir/status-install.json" --step-timeout "${RUNAI_STEP_TIMEOUT:-15m}" -y > "$WORK/runai/install.out" 2>&1 ||
    { tail -40 "$WORK/runai/install.out"; die "the installer - $WORK/runai/install.out"; }
}

# -------------------------------------------------------------- 4b. attach
stage_attach() {
  say "4b. the installed Run:ai, to the Gateway"
  # Not written until the switch has been done by hand once.
  die "attach is not here yet: stages 1 to 3 are done and Run:ai is untouched"
}

# --------------------------------------------------------------- 5. verify
routes_ok() {
  kubectl get httproute -A -o json | jq -e --arg gw "$GW_NAME" --arg ns "$GW_NS" '
    [.items[] | . as $i | select(any(.spec.parentRefs[]?; .name == $gw and (.namespace // $i.metadata.namespace) == $ns))] as $r
    | ($r | length) >= $n and
      all($r[]; any(.status.parents[]?; ([.conditions[]? | select(.type == "Accepted" or .type == "ResolvedRefs") | .status] | length == 2 and all(. == "True"))))' \
    --argjson n "$1" >/dev/null
}
stage_verify() {
  say "5. verify"
  local fail=0 code want=2
  if [[ "$RUN_FROM" == auto ]]; then
    if have -n "$POD_NS" pod runner; then RUN_FROM=pod; else RUN_FROM=host; fi
  fi
  ok() { echo "    ok    $*"; }
  bad() { echo "    FAIL  $*"; fail=1; }
  gateway_ready && ok "Gateway $GW_NS/$GW_NAME is accepted and programmed, with its three listeners" ||
    bad "Gateway $GW_NS/$GW_NAME"
  have -n knative-serving httproute knative-serving && want=3
  poll 300 routes_ok "$want" && ok "routes of the Gateway are accepted: $(kubectl get httproute -A -o json |
    jq -r --arg gw "$GW_NAME" '[.items[] | select(any(.spec.parentRefs[]?; .name == $gw)) | .metadata.namespace + "/" + .metadata.name] | join(", ")')" ||
    bad "routes of the Gateway (kubectl get httproute -A)"
  ((want == 3)) || echo "    note  no route of Knative: inference is not reachable through the Gateway"
  local ca=()
  if [[ "$RUN_FROM" == pod ]]; then ca=(--cacert /work/certs/ca.crt); else ca=(--cacert "$CERTS/ca.crt"); fi
  code="$(at curl -s -o /dev/null -w '%{http_code}' --max-time 15 "${ca[@]}" "https://$DOMAIN/")"
  [[ "$code" == 200 ]] && ok "https://$DOMAIN/ answers 200 through the Gateway, its certificate checked (from $RUN_FROM)" ||
    bad "https://$DOMAIN/ answered '$code' (from $RUN_FROM)"
  code="$(at curl -s -o /dev/null -w '%{http_code}' --max-time 15 "${ca[@]}" "https://$DOMAIN/auth/realms/runai/.well-known/openid-configuration")"
  [[ "$code" == 200 ]] && ok "the identity provider answers at its name" || bad "the identity provider answered '$code'"
  runai_available() {
    kubectl -n runai get runaiconfig runai -o json 2>/dev/null |
      jq -e '[.status.conditions[]? | select(.type == "Available") | .status] == ["True"]' >/dev/null
  }
  poll 600 runai_available && ok "the cluster's RunaiConfig is Available" || bad "the cluster's RunaiConfig is not Available"
  if ((fail)); then die "verify"; fi
  echo
  echo "  Run:ai:   https://$DOMAIN  (names resolve to $VIP)"
  echo "  CA:       $CERTS/ca.crt"
  echo "  account:  the user in ConfigMap runai-backend/runai-backend-tenants-manager (ADMIN_USERNAME),"
  echo "            its password in Secret runai-backend/runai-backend-gen-tenants-manager (ADMIN_PASSWORD)"
}

# -------------------------------------------------------------------- main
if [[ "$ONLY" == verify ]]; then
  [[ -n "$VIP" && -n "$DOMAIN" ]] || die "VIP and DOMAIN"
  stage_verify
  exit 0
fi
stage_check
[[ "$ONLY" == check ]] && exit 0
confirm "go on?" || exit 0
stage_loxilb
stage_gateway
if [[ "$MODE" == install ]]; then stage_install; else stage_attach; fi
stage_verify
