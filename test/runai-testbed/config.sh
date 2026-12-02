#!/bin/bash
# Bring up the testbed Run:ai is installed on: a Kind cluster, a loxilb beside
# it, and the Gateway Run:ai's installer is pointed at.
#
#   ./config.sh                   # build kube-loxilb (once per commit), wire the testbed
#   SKIP_BUILD=1 ./config.sh      # fail rather than build a missing kube-loxilb image
#   KLB_IMAGE=<image> ./config.sh # a kube-loxilb image that is already built
#
# Topology - loxilb runs as a container beside the cluster nodes, on one docker
# network, as in test/e2e-inference-gwapi; the names and addresses are apart
# from that testbed's, so both can be up at once:
#
#   rai-net 198.18.100.0/24 (bridge br-rai), host 198.18.100.254
#     rai-llb1   198.18.100.1    loxilb, REST :11111; the Gateway's address, :443
#     rai-dns    198.18.100.53   CoreDNS: every name under loxilb.test is the Gateway's
#     Kind nodes from 198.18.100.128/25: rai-control-plane, rai-worker, rai-worker2..
#                pods 10.244.0.0/16, services 10.96.0.0/16
#
# Nothing here is Run:ai's: smoke.sh checks the testbed without it, and
# install-runai.sh installs it.
set -u
source "$(dirname "$0")/env.sh"
HERE="$RAI_HERE"
mkdir -p "$WORK" "$BIN" "$CERTS"

for tool in docker git curl jq openssl python3 sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || die "$tool is needed"
done
python3 -c 'import yaml' 2>/dev/null || die "python3 needs pyyaml"
sudo -n true 2>/dev/null || die "passwordless sudo is needed (sysctl, resolvectl)"
# A cluster that is up may have Run:ai on it, which is an hour to put back.
cluster_exists && die "cluster $CLUSTER is up: ./rmconfig.sh takes it down, and what is installed on it"

arch() { case "$(uname -m)" in x86_64) echo amd64 ;; aarch64 | arm64) echo arm64 ;; *) return 1 ;; esac; }

# raise <sysctl> <minimum> - the limits every Kind node shares with the host.
# With Ubuntu's 128 inotify instances, containerd's CRI plugin fails to start
# on some of five nodes ("too many open files") and those nodes stay NotReady;
# with 200 keys, containers past a hundred stall. The values are the ones
# Run:ai's local-dev.sh sets for the same five nodes.
raise() {
  local cur
  cur="$(sysctl -n "$1")" || return 1
  ((cur >= $2)) && return 0
  sudo -n sysctl -qw "$1=$2" || { echo "cannot raise $1 from $cur: sudo sysctl -w $1=$2"; return 1; }
  echo "$1: $cur -> $2"
}

# get_tool <name> <version> <url> <url of its checksum> - a binary in $BIN,
# fetched once for a version and only if it is what the checksum names.
get_tool() {
  local name=$1 mark="$BIN/.$1-$2" sum
  [[ -x "$BIN/$name" && -f "$mark" ]] && return 0
  sum="$(curl -fsSL --retry 3 "$4" | awk '{print $1; exit}')"
  [[ ${#sum} -eq 64 ]] || { echo "no checksum at $4"; return 1; }
  echo "fetching $name $2"
  curl -fsSL --retry 3 -o "$BIN/$name.tmp" "$3" || { echo "cannot fetch $3"; return 1; }
  echo "$sum  $BIN/$name.tmp" | sha256sum -c --status ||
    { echo "$3 is not what $4 names"; rm -f "$BIN/$name.tmp"; return 1; }
  rm -f "$BIN"/."$name"-*
  chmod +x "$BIN/$name.tmp" && mv "$BIN/$name.tmp" "$BIN/$name" && touch "$mark"
}

# have_image <image> - local, or pulled.
have_image() {
  docker image inspect "$1" >/dev/null 2>&1 && return 0
  echo "pulling $1"
  docker pull -q "$1" >/dev/null
}

# build_klb <rev> - a kube-loxilb image of one commit, built from a clone so
# the working tree does not leak into it.
build_klb() {
  local image src log
  image="$(klb_image "$1")" || return 1
  if docker image inspect "$image" >/dev/null 2>&1; then
    echo "reusing $image"
    return 0
  fi
  [[ -z "${KLB_IMAGE:-}" ]] || { echo "$image is not a local image"; return 1; }
  [[ -z "${SKIP_BUILD:-}" ]] || { echo "$image is missing and SKIP_BUILD is set"; return 1; }
  src="$WORK/klb-src"
  rm -rf "$src"
  git clone -q "$REPO" "$src" &&
    git -C "$src" -c advice.detachedHead=false checkout -q "$(git -C "$REPO" rev-parse "$1")" || return 1
  log="$WORK/build-$(klb_tag "$1").log"
  echo "building $image"
  docker build --build-arg GIT_VERSION="$(klb_tag "$1")" -t "$image" "$src" > "$log" 2>&1 || {
    echo "build failed - see $log"; return 1; }
}

# mkcert <file name> <dns name>... - a server certificate of the testbed's CA
# for the names, the first of which is its subject.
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

# tls_secret <namespace> <secret> <certificate's file name>
tls_secret() {
  kubectl -n "$1" create secret tls "$2" --cert="$CERTS/$3.crt" --key="$CERTS/$3.key" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}

say "0. host limits and tools"
raise fs.inotify.max_user_instances 8192 || die "inotify instances"
raise fs.inotify.max_user_watches 524288 || die "inotify watches"
raise kernel.keys.maxkeys 800 || die "kernel keys"
raise kernel.keys.maxbytes 200000 || die "kernel key bytes"
ARCH="$(arch)" || die "no kind for $(uname -m)"
get_tool kind "$KIND_VERSION" "https://kind.sigs.k8s.io/dl/$KIND_VERSION/kind-linux-$ARCH" \
  "https://kind.sigs.k8s.io/dl/$KIND_VERSION/kind-linux-$ARCH.sha256sum" || die "kind"
get_tool kubectl "$KUBECTL_VERSION" "https://dl.k8s.io/release/$KUBECTL_VERSION/bin/linux/$ARCH/kubectl" \
  "https://dl.k8s.io/release/$KUBECTL_VERSION/bin/linux/$ARCH/kubectl.sha256" || die "kubectl"
have_image "$LLB_IMAGE" || die "$LLB_IMAGE"
have_image "$LOXILB_INGRESS_IMAGE" || die "$LOXILB_INGRESS_IMAGE"
have_image "$NETTEST_IMAGE" || die "$NETTEST_IMAGE"

say "1. kube-loxilb image ($KLB_REV)"
build_klb "$KLB_REV" || die "kube-loxilb $KLB_REV"

say "2. network $NET $NET_SUBNET"
# No cluster is up (checked above), so what is left of an earlier run is only
# these.
docker rm -f "$LLB_NAME" "$DNS_NAME" >/dev/null 2>&1
host_dns_off
docker network rm "$NET" >/dev/null 2>&1
docker network create "$NET" --subnet "$NET_SUBNET" --gateway "$NET_GATEWAY" --ip-range "$NET_RANGE" \
  -o "com.docker.network.bridge.name=$NET_BRIDGE" >/dev/null || die "network $NET"

say "3. loxilb $LLB_NAME ($LLB_IMAGE)"
# Without the API-key store the other testbed gives its gateways: no rule here
# asks for a credential.
docker run -d --name "$LLB_NAME" --network "$NET" --ip "$LLB_ADDR" --privileged --cap-add SYS_ADMIN \
  --entrypoint /root/loxilb-io/loxilb/loxilb "$LLB_IMAGE" >/dev/null || die "$LLB_NAME"
wait_rest "$LLB_ADDR" || die "$LLB_NAME"

say "4. Kind cluster $CLUSTER (${KIND_NODE_IMAGE%@*}, 1 control-plane + $WORKERS workers)"
{
  cat <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  podSubnet: $POD_CIDR
  serviceSubnet: $SVC_CIDR
nodes:
  - role: control-plane
    image: $KIND_NODE_IMAGE
EOF
  for ((i = 0; i < WORKERS; i++)); do printf '  - role: worker\n    image: %s\n' "$KIND_NODE_IMAGE"; done
} > "$WORK/kind.yaml"
# The nodes join the network made above rather than one of Kind's own, which
# is how loxilb comes to be on their segment.
KIND_EXPERIMENTAL_DOCKER_NETWORK="$NET" kind create cluster --name "$CLUSTER" --config "$WORK/kind.yaml" \
  --kubeconfig "$KUBECONFIG" --wait 300s > "$WORK/kind-create.log" 2>&1 ||
  die "kind create cluster - see $WORK/kind-create.log"
kubectl wait --for=condition=Ready nodes --all --timeout=300s >/dev/null || die "nodes are not Ready"
for node in $(nodes); do
  addr="$(node_addr "$node")"
  case "$addr" in
    "" | "$LLB_ADDR" | "$DNS_ADDR" | "$NET_GATEWAY") die "address '$addr' of $node is unusable" ;;
  esac
  echo "$node $addr"
done

say "5. images into the cluster, and the Gateway API CRDs ($GWAPI_VERSION)"
kind load docker-image --name "$CLUSTER" "$(klb_image "$KLB_REV")" "$LOXILB_INGRESS_IMAGE" "$NETTEST_IMAGE" \
  > "$WORK/kind-load.log" 2>&1 || die "kind load - see $WORK/kind-load.log"
kubectl apply -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GWAPI_VERSION/standard-install.yaml" >/dev/null || die "Gateway API CRDs"

say "6. names: $DNS_NAME, the cluster's CoreDNS, the host's resolver"
# Run:ai's installer on the host and Run:ai's services in the cluster both
# find the Gateway by name, and a workload's host is a new name each time, so
# the names are answered by a server rather than written into /etc/hosts.
[[ -n "$DNS_IMAGE" ]] ||
  DNS_IMAGE="$(kubectl -n kube-system get deploy coredns -o jsonpath='{.spec.template.spec.containers[0].image}')"
have_image "$DNS_IMAGE" || die "$DNS_IMAGE"
mkdir -p "$WORK/dns"
cat > "$WORK/dns/Corefile" <<EOF
$DNS_ZONE:53 {
    template IN A {
        answer "{{ .Name }} 60 IN A $VIP"
    }
    template IN AAAA {
        rcode NOERROR
    }
    errors
    log
}
EOF
docker run -d --name "$DNS_NAME" --network "$NET" --ip "$DNS_ADDR" \
  -v "$WORK/dns/Corefile:/Corefile:ro" "$DNS_IMAGE" -conf /Corefile >/dev/null || die "$DNS_NAME"
kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}' > "$WORK/dns/cluster.Corefile" || die "the cluster's Corefile"
grep -q "^$DNS_ZONE:53" "$WORK/dns/cluster.Corefile" ||
  printf '%s:53 {\n    errors\n    cache 30\n    forward . %s\n}\n' "$DNS_ZONE" "$DNS_ADDR" >> "$WORK/dns/cluster.Corefile"
kubectl -n kube-system create configmap coredns --from-file=Corefile="$WORK/dns/cluster.Corefile" \
  --dry-run=client -o yaml | kubectl replace -f - >/dev/null || die "the cluster's Corefile"
kubectl -n kube-system rollout restart deploy/coredns >/dev/null &&
  kubectl -n kube-system rollout status deploy/coredns --timeout=120s >/dev/null || die "the cluster's CoreDNS"
host_dns_on || die "the host's resolver: resolvectl on $NET_BRIDGE"
poll 30 host_resolves "probe.$DOMAIN" ||
  die "the host does not resolve probe.$DOMAIN to $VIP (resolvectl status $NET_BRIDGE; docker logs $DNS_NAME)"
pod_resolves() {
  [[ "$(kubectl run "rai-dnscheck-$RANDOM" --image="$NETTEST_IMAGE" --image-pull-policy=IfNotPresent \
    --restart=Never --rm -i --quiet --command -- getent ahostsv4 "probe.$DOMAIN" 2>/dev/null |
    awk 'NR==1{print $1}')" == "$VIP" ]]
}
for ((i = 0; i < 10; i++)); do pod_resolves && break; sleep 3; done
((i < 10)) || die "a pod does not resolve probe.$DOMAIN to $VIP"

say "7. certificates ($CERTS)"
# The CA is kept from one run to the next, so that a browser it was imported
# into goes on trusting the testbed. The certificates are made again when the
# names change.
if [[ ! -f "$CERTS/ca.crt" || ! -f "$CERTS/ca.key" ]]; then
  openssl req -x509 -newkey rsa:4096 -nodes -days 3650 -subj "/CN=rai-testbed-ca" \
    -keyout "$CERTS/ca.key" -out "$CERTS/ca.crt" >/dev/null 2>&1 || die "the CA"
  rm -f "$CERTS/names"
fi
if [[ "$(cat "$CERTS/names" 2>/dev/null)" != "$DOMAIN $INFER_DOMAIN" ]]; then
  # cluster is the one Run:ai's installer is given for the cluster, and puts in
  # runai-cluster-domain-tls-secret itself: the secret made here has to be the
  # same certificate, or the listener's changes in the middle of the install.
  mkcert cp "$DOMAIN" && mkcert cluster "$DOMAIN" "*.$DOMAIN" && mkcert star "*.$DOMAIN" &&
    mkcert inference "*.$INFER_DOMAIN" || die "certificates"
  echo "$DOMAIN $INFER_DOMAIN" > "$CERTS/names"
fi
# loxilb-ingress's own, for a name no listener has a certificate for.
[[ -f "$CERTS/ingress-default.crt" ]] ||
  openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=loxilb-ingress" \
    -keyout "$CERTS/ingress-default.key" -out "$CERTS/ingress-default.crt" >/dev/null 2>&1 || die "loxilb-ingress certificate"

say "8. kube-loxilb $(klb_tag "$KLB_REV") and loxilb-ingress ($LOXILB_INGRESS_IMAGE)"
git -C "$REPO" show "$KLB_REV:manifest/gateway-api/kube-loxilb.yaml" > "$WORK/kube-loxilb.src.yaml" || die "manifest"
KLB_IMAGE_REF="$(klb_image "$KLB_REV")" LOXIURL="http://$LLB_ADDR:11111" VIP_POOL="$VIP_POOL" \
  python3 "$HERE/gen-kube-loxilb.py" "$WORK/kube-loxilb.src.yaml" > "$WORK/kube-loxilb.yaml" || die "manifest"
kubectl apply -f "$WORK/kube-loxilb.yaml" >/dev/null || die "kube-loxilb"
kubectl apply -f - >/dev/null <<EOF || die "GatewayClass"
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: $GW_CLASS
spec:
  controllerName: loxilb.io/loxilb
EOF
kubectl -n kube-system create secret generic loxilb-ssl --from-file=server.crt="$CERTS/ingress-default.crt" \
  --from-file=server.key="$CERTS/ingress-default.key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null || die "loxilb-ssl"
git -C "$REPO" show "$KLB_REV:manifest/gateway-api/loxilb-ingress-deploy.yml" |
  sed -e "s|image: \"ghcr.io/loxilb-io/loxilb-ingress:latest\"|image: \"$LOXILB_INGRESS_IMAGE\"|" \
      -e 's|imagePullPolicy: Always|imagePullPolicy: IfNotPresent|' > "$WORK/loxilb-ingress.yaml" || die "loxilb-ingress manifest"
kubectl apply -f "$WORK/loxilb-ingress.yaml" >/dev/null || die "loxilb-ingress"
kubectl -n kube-system rollout status deploy/kube-loxilb --timeout=180s >/dev/null || die "kube-loxilb rollout"
# A pod on each node the DaemonSet tolerates: the workers.
kubectl -n kube-system rollout status ds/loxilb-ingress --timeout=300s >/dev/null || die "loxilb-ingress rollout"

say "9. the Gateway $GW_NS/$GW_NAME at $VIP:443"
# Run:ai's installer checks the Gateway before it installs anything, so the
# Gateway, its namespace and its certificates are here first.
kubectl create namespace "$GW_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null || die "namespace $GW_NS"
tls_secret "$GW_NS" runai-cluster-domain-tls-secret cluster &&
  tls_secret "$GW_NS" runai-cluster-domain-star-tls-secret star &&
  tls_secret "$GW_NS" runai-cluster-inference-tls-secret inference || die "the listeners' certificates"
# Run:ai's document's Gateway, with three things more. allowedRoutes: without
# it a listener takes routes of its own namespace only, and all of Run:ai's
# but one are in others. The address, which is loxilb's. And onearm: clients,
# loxilb and nodes are on one segment, so without loxilb's address as the
# source the answers go past it.
cat > "$WORK/gateway.yaml" <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: $GW_NAME
  namespace: $GW_NS
  annotations: {loxilb.io/lbmode: onearm}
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

say "testbed is up"
echo "  export KUBECONFIG=$KUBECONFIG PATH=$BIN:\$PATH"
echo "  Gateway $GW_NS/$GW_NAME at $VIP:443 for $DOMAIN, *.$DOMAIN, *.$INFER_DOMAIN"
echo "  CA $CERTS/ca.crt"
kubectl -n kube-system logs deploy/kube-loxilb 2>/dev/null | grep -m1 "Build:"
echo "  next: ./smoke.sh, then ./install-runai.sh"
