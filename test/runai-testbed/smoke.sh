#!/bin/bash
# Check the testbed before Run:ai is on it.
#
#   ./smoke.sh          # put the routes up, check, take them down
#   KEEP=1 ./smoke.sh   # leave them up, to look at
#   ./smoke.sh clean    # take down what a KEEP=1 run left
#
# Installing Run:ai brings everything in at once. What is new in this testbed
# is checked first, with routes of the shapes Run:ai makes
# (test/e2e-inference-gwapi's D19) and echo backends behind them:
#
#   - kube-loxilb and loxilb-ingress on this Kubernetes, in Kind
#   - the way in through a NodePort of each of several nodes
#   - the way from a pod to the Gateway's address, which Run:ai's own services
#     take to reach its control plane
#   - the names, from the host and from a pod
#
# A failure here is the testbed's or kube-loxilb's, not Run:ai's.
set -u
source "$(dirname "$0")/env.sh"
HERE="$RAI_HERE"
ECHO_SERVE="$REPO/test/e2e-inference-gwapi/fixtures/echo-serve.sh"
CA="$CERTS/ca.crt"
fails=0
ok()   { echo "  [OK]   $1"; }
bad()  { echo "  [FAIL] $1${2:+ - $2}"; fails=$((fails+1)); }
note() { echo "  [NOTE] $1"; }
check() { if [[ "$2" == "$3" ]]; then ok "$1"; else bad "$1" "got '$2', want '$3'"; fi; }

SMOKE_NS="rai-smoke-cp rai-smoke-kn rai-smoke-proj1 rai-smoke-client"
gw_ingresses() {
  kubectl get ingress -A -o json | jq -r --arg gw "$GW_NAME" \
    '[.items[] | select(.metadata.annotations["parent-gateway"] == $gw) | "\(.metadata.namespace)/\(.metadata.name)"] | join(",")'
}
clean() {
  # The Gateway's namespace is Run:ai's too: only what is labelled goes.
  kubectl -n "$GW_NS" delete httproute,deploy,svc,configmap -l rai-smoke=true --wait=false >/dev/null 2>&1
  kubectl delete namespace $SMOKE_NS --wait=false >/dev/null 2>&1
  gone() { [[ -z "$(gw_ingresses)" ]] && ! kubectl get namespace $SMOKE_NS 2>/dev/null | grep -q rai-smoke; }
  poll 180 gone
}
if [[ "${1:-}" == clean ]]; then
  clean || die "what the check put up is not gone: $(gw_ingresses)"
  echo "smoke check removed"
  exit 0
fi

[[ -f "$ECHO_SERVE" ]] || die "no echo backend at $ECHO_SERVE"
kubectl get namespace runai-backend >/dev/null 2>&1 && die "Run:ai is installed here: this check is for before it"
gateway_ready || die "the Gateway is not ready: ./config.sh"

# backend <namespace> <name> <service port> - an echo backend, which answers
# with its name. Service ports differ from the pods' 8000, as Kourier's 80 does
# from 8080.
backend() {
  kubectl create namespace "$1" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$1" create configmap rai-smoke-echo --from-file=serve.sh="$ECHO_SERVE" --dry-run=client -o yaml |
    kubectl label --local -f - rai-smoke=true -o yaml | kubectl apply -f - >/dev/null
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: $2, namespace: $1, labels: {rai-smoke: "true"}}
spec:
  replicas: 1
  selector: {matchLabels: {app: $2}}
  template:
    metadata: {labels: {app: $2}}
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: server
          image: $NETTEST_IMAGE
          imagePullPolicy: IfNotPresent
          env: [{name: SVC, value: "$2"}]
          command: ["socat", "tcp-l:8000,fork,reuseaddr", "exec:/bin/bash /scripts/serve.sh"]
          readinessProbe: {tcpSocket: {port: 8000}, periodSeconds: 1}
          volumeMounts: [{name: scripts, mountPath: /scripts}]
      volumes: [{name: scripts, configMap: {name: rai-smoke-echo}}]
---
apiVersion: v1
kind: Service
metadata: {name: $2, namespace: $1, labels: {rai-smoke: "true"}}
spec:
  selector: {app: $2}
  ports: [{port: $3, targetPort: 8000}]
YAML
}

say "1. echo backends, routes of Run:ai's shapes, a client on every node"
backend rai-smoke-cp traefik 8080
backend "$GW_NS" smoke-cluster-api 4190
backend rai-smoke-kn kourier 80
backend rai-smoke-proj1 wl 8888
kubectl create namespace rai-smoke-client --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n rai-smoke-client create configmap ca --from-file=ca.crt="$CA" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl apply -f - >/dev/null <<YAML
# The control plane's: everything of the domain, with response headers asked
# for that the Ingress path does not carry.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: runai-backend, namespace: rai-smoke-cp}
spec:
  parentRefs: [{name: $GW_NAME, namespace: $GW_NS}]
  hostnames: [$DOMAIN]
  rules:
    - matches: [{path: {type: PathPrefix, value: /}}]
      filters:
        - type: ResponseHeaderModifier
          responseHeaderModifier:
            set: [{name: X-Frame-Options, value: SAMEORIGIN}]
      backendRefs: [{name: traefik, port: 8080}]
---
# The cluster operator's, in the Gateway's own namespace.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: smoke-cluster-api, namespace: $GW_NS, labels: {rai-smoke: "true"}}
spec:
  parentRefs: [{name: $GW_NAME, namespace: $GW_NS}]
  hostnames: [$DOMAIN]
  rules:
    - matches: [{path: {type: PathPrefix, value: /cluster-api}}]
      backendRefs: [{name: smoke-cluster-api, port: 4190}]
---
# The installer's: every inference host to Kourier, by a rule without matches.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: knative-serving, namespace: rai-smoke-kn}
spec:
  parentRefs: [{name: $GW_NAME, namespace: $GW_NS}]
  hostnames: ["*.$INFER_DOMAIN"]
  rules:
    - backendRefs: [{name: kourier, port: 80}]
---
# A workload by host.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: wl-host, namespace: rai-smoke-proj1}
spec:
  parentRefs: [{name: $GW_NAME, namespace: $GW_NS}]
  hostnames: [proj1-wl.$DOMAIN]
  rules:
    - matches: [{path: {type: PathPrefix, value: /}}]
      backendRefs: [{name: wl, port: 8888}]
---
# On every node, the control plane's too: the way from a pod to the Gateway's
# address starts at each of them.
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: client, namespace: rai-smoke-client}
spec:
  selector: {matchLabels: {app: client}}
  template:
    metadata: {labels: {app: client}}
    spec:
      terminationGracePeriodSeconds: 1
      tolerations: [{operator: Exists}]
      containers:
        - name: client
          image: $NETTEST_IMAGE
          imagePullPolicy: IfNotPresent
          command: ["sleep", "infinity"]
          volumeMounts: [{name: ca, mountPath: /ca}]
      volumes: [{name: ca, configMap: {name: ca}}]
YAML
kubectl -n rai-smoke-client rollout status ds/client --timeout=180s >/dev/null || bad "clients" "not on every node"

# ask <host> <path> [curl arguments] - the name of the backend that answers,
# asked from the host by name, with the certificate checked against the CA.
ask() {
  local host=$1 path=$2
  shift 2
  curl -s --max-time 10 --cacert "$CA" "$@" "https://$host$path" | sed -n 's/^svc=//p'
}
HOSTS=("$DOMAIN /" "$DOMAIN /cluster-api/v1" "proj1-wl.$DOMAIN /" "svc1-ns1.$INFER_DOMAIN /v1/chat")
WANT="traefik,smoke-cluster-api,wl,kourier"
all_from_host() {
  local hp out=""
  for hp in "${HOSTS[@]}"; do out+="${out:+,}$(ask ${hp% *} "${hp#* }")"; done
  echo "$out"
}
served() { [[ "$(all_from_host)" == "$WANT" ]]; }
poll 180 served

say "2. status"
check "the Gateway is accepted and programmed, with its three listeners" "$(gateway_ready && echo yes)" "yes"
cond() { # <namespace> <route> -> status of this controller's Accepted and ResolvedRefs
  kubectl -n "$1" get httproute "$2" -o json | jq -r '[.status.parents[]? | select(.controllerName=="loxilb.io/loxilb")
    | .conditions[]? | select(.type=="Accepted" or .type=="ResolvedRefs") | "\(.type)=\(.status)"] | sort | join(" ")'
}
for r in rai-smoke-cp/runai-backend "$GW_NS/smoke-cluster-api" rai-smoke-kn/knative-serving rai-smoke-proj1/wl-host; do
  check "route $r" "$(cond "${r%/*}" "${r#*/}")" "Accepted=True ResolvedRefs=True"
done
check "the route with a filter says the filter is not applied" \
  "$(kubectl -n rai-smoke-cp get httproute runai-backend -o json | jq -r '[.status.parents[]?.conditions[]? | select(.type=="Accepted") | .message] | join(" ")' | grep -c 'ResponseHeaderModifier')" "1"
# The certificates are the Gateway's, so the Ingresses are with it, each with
# its listener's Secret; Knative's host is under both wildcard listeners when
# the inference domain is under the cluster's, and is the more specific one's.
check "each route's Ingress is in the Gateway's namespace, with its listener's Secret" \
  "$(kubectl get ingress -A -o json | jq -r --arg gw "$GW_NAME" '[.items[] | select(.metadata.annotations["parent-gateway"] == $gw)
     | "\(.metadata.namespace)/\(.metadata.annotations["parent-http-route"])=\(.metadata.annotations["parent-listener"]):\([.spec.tls[]?.secretName] | join("+"))"] | sort | join(" ")')" \
  "$GW_NS/knative-serving=https-inference:runai-cluster-inference-tls-secret $GW_NS/runai-backend=https-cluster-domain:runai-cluster-domain-tls-secret $GW_NS/smoke-cluster-api=https-cluster-domain:runai-cluster-domain-tls-secret $GW_NS/wl-host=https-workloads:runai-cluster-domain-star-tls-secret"
check "loxilb-ingress is ready on every worker" \
  "$(kubectl -n kube-system get ds loxilb-ingress -o jsonpath='{.status.numberReady}')" "$WORKERS"
NODE_ADDRS="$(for n in $(nodes); do node_addr "$n"; done | sort | tr '\n' ' ')"
EPS="$(curl -s --max-time 5 "$(rest "$LLB_ADDR")/config/loadbalancer/all" | jq -r --arg vip "$VIP" \
  '[(.lbAttr // [])[] | select(.serviceArguments.externalIP == $vip and .serviceArguments.port == 443)
    | .endpoints[]? | "\(.endpointIP):\(.targetPort)"] | sort | join(" ")')"
note "loxilb's rule for $VIP:443 goes to: ${EPS:-nothing}"
check "and every one of them is a node" \
  "$(for e in $EPS; do [[ " $NODE_ADDRS" == *" ${e%:*} "* ]] || echo "$e"; done | tr '\n' ' ')" ""
[[ -n "$EPS" ]] || bad "loxilb has a rule for $VIP:443"

say "3. from the host, by name"
check "the host resolves a workload's host" "$(host_resolves "proj1-wl.$DOMAIN" && echo yes)" "yes"
check "control plane, cluster API, workload, inference" "$(all_from_host)" "$WANT"
fp() { openssl x509 -noout -fingerprint -sha256 2>/dev/null; }
served_fp() { echo | openssl s_client -connect "$VIP:443" -servername "$1" 2>/dev/null | fp; }
for hc in "$DOMAIN=cluster" "proj1-wl.$DOMAIN=star" "svc1-ns1.$INFER_DOMAIN=inference"; do
  check "${hc%=*} is given its listener's certificate (${hc#*=})" "$(served_fp "${hc%=*}")" "$(fp < "$CERTS/${hc#*=}.crt")"
done
n=0
for ((i = 0; i < 100; i++)); do [[ "$(ask "$DOMAIN" /)" == traefik ]] && n=$((n+1)); done
check "a hundred requests are all answered" "$n" "100"

say "4. through each node's NodePort, past loxilb"
NODEPORT="$(kubectl -n "$GW_NS" get svc "$GW_NAME-ingress-service" -o jsonpath='{.spec.ports[?(@.port==443)].nodePort}')"
for node in $(nodes); do
  addr="$(node_addr "$node")"
  check "$node ($addr:$NODEPORT)" "$(ask "$DOMAIN" / --connect-to "$DOMAIN:443:$addr:$NODEPORT")" "traefik"
done

say "5. from a pod on each node, by name"
for pod in $(kubectl -n rai-smoke-client get pods -l app=client -o jsonpath='{range .items[*]}{.metadata.name}@{.spec.nodeName}{"\n"}{end}' | sort -t@ -k2); do
  out=""
  for hp in "${HOSTS[@]}"; do
    out+="${out:+,}$(kubectl -n rai-smoke-client exec "${pod%@*}" -- curl -s --max-time 10 --cacert /ca/ca.crt \
      "https://${hp% *}${hp#* }" 2>/dev/null | sed -n 's/^svc=//p')"
  done
  check "from ${pod#*@}" "$out" "$WANT"
done

if [[ -n "${KEEP:-}" ]]; then
  say "left up (./smoke.sh clean)"
else
  say "6. taking it down"
  clean && ok "the routes' Ingresses are gone with them" || bad "what the check put up is gone" "$(gw_ingresses)"
  check "the Gateway is still accepted and programmed" "$(gateway_ready && echo yes)" "yes"
fi

echo
if ((fails == 0)); then echo "PASS"; else echo "FAIL: $fails"; fi
exit $((fails > 0))
