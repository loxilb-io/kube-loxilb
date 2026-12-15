#!/bin/bash
# HTTPRoutes served directly on a Gateway's HTTP listener, as host and path
# rules of loxilb-inference-gateway (--gatewayAPIDirectRoutes), on a live
# cluster and live gateways.
#
# Run after validation.sh and validation-auth.sh: it turns the flag on, which
# the older kube-loxilb build the credential checks downgrade to does not know.
#
# One sentinel at the end: SCENARIO-e2e-direct [OK] or [FAILED].
set -u
source "$(dirname "$0")/env.sh"
HERE="$E2E_HERE"
PORT=8090
TLS_PORT=8453

fails=0
ok()   { echo "  [OK]   $1"; }
bad()  { echo "  [FAIL] $1${2:+ - $2}"; fails=$((fails+1)); }
note() { echo "  [NOTE] $1"; }
check() { if [[ "$2" == "$3" ]]; then ok "$1"; else bad "$1" "got '$2', want '$3'"; fi; }
poll() { local t=$1; shift; for ((i=0;i<t;i++)); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }

rules() { curl -s --max-time 5 "$(rest "$1")/config/loadbalancer/all"; }
# direct_rules <gateway addr> - the rules on the VIP's direct port
direct_rules() {
  rules "$1" | jq -c --arg ip "$VIP" --argjson p "$PORT" \
    '[.lbAttr[]? | select(.serviceArguments.externalIP==$ip and .serviceArguments.port==$p)]'
}
rule_keys() { direct_rules "$1" | jq -r '[.[] | .serviceArguments | "\(.host)|\(.path_prefix)|\(.path_match_mode)|\(.mode)"] | sort | join(" ")'; }
gen() { kubectl -n web get svc -l loxilb.io/gateway-route=true -o json; }
# A rule's Service is installed once its status names the address - as an IP,
# or, in a zone, as the zone's hostname for it (llb-12.12.12.1).
installed_count() {
  gen | jq --arg ip "$VIP" '[.items[] | select(any(.status.loadBalancer.ingress[]?;
                              .ip==$ip or ((.hostname // "") | endswith("-" + $ip))))] | length'
}
# ask <host> <path> - "<body> <status>" of one request through the VIP
ask() { echo "$(body "$1" "$2") $(code "$1" "$2")"; }
body() { curl -s --max-time 5 -H "Host: $1" "http://$VIP:$PORT$2"; }
code() { curl -s -o /dev/null --max-time 5 -w '%{http_code}' -H "Host: $1" "http://$VIP:$PORT$2"; }
# pods_of <app> - the addresses of its pods that are not going away
pods_of() {
  kubectl -n web get pods -l "app=$1" -o json |
    jq -r '[.items[] | select(.metadata.deletionTimestamp == null and .status.podIP != null) | .status.podIP] | sort | join(",")'
}
route_cond() { # <route> <type> -> status/reason/message of this controller's condition
  kubectl -n web get httproute "$1" -o json |
    jq -r --arg t "$2" '.status.parents[]? | select(.controllerName=="loxilb.io/loxilb")
                        | .conditions[]? | select(.type==$t) | "\(.status)/\(.reason)/\(.message)"' | head -1
}
# Conditions to poll for.
installed_is() { [[ "$(installed_count)" == "$1" ]]; }
rules_are() { [[ "$(rule_keys "$1")" == "$2" ]]; }
served_by() { body "$1" "$2" | grep -q "^$3-"; }
api_endpoints_are() {
  [[ "$(direct_rules "$IGW1_ADDR" | jq -r '.[] | select(.serviceArguments.path_prefix=="/api") | [.endpoints[].endpointIP] | sort | join(",")')" == "$1" ]]
}
l4_rules_are() { # <count> - the rules on VIP:PORT with no host, on igw1
  [[ "$(direct_rules "$IGW1_ADDR" | jq '[.[] | select((.serviceArguments.host // "") == "")] | length')" == "$1" ]]
}
only_l4_on() { # <gateway addr> - on VIP:PORT, one rule with no host and none with one
  [[ "$(direct_rules "$1" | jq -r '[([.[] | select((.serviceArguments.host // "") == "")] | length),
                                    ([.[] | select((.serviceArguments.host // "") != "")] | length)] | join(":")')" == 1:0 ]]
}
host_rules_are() {
  [[ "$(direct_rules "$IGW1_ADDR" | jq --arg h "$1" '[.[] | select(.serviceArguments.host==$h)] | length')" == "$2" ]]
}
ingress_ports_are() { [[ "$(kubectl -n web get svc direct-gw-ingress-service -o json 2>/dev/null | jq -r '[.spec.ports[]?.port] | sort | join(",")')" == "$1" ]]; }
http_ingresses_are() {
  [[ "$(kubectl -n web get ingress -o json | jq -r '[.items[] | select(.metadata.annotations["parent-listener"]=="http")] | length')" == "$1" ]]
}
https_ingresses_are() {
  [[ "$(kubectl -n web get ingress -o json | jq -r '[.items[] | select(.metadata.annotations["parent-listener"]=="https")] | length')" == "$1" ]]
}
programmed() { [[ "$(kubectl -n web get gateway direct-gw -o json | jq -r '.status.conditions[] | select(.type=="Programmed") | .status')" == True ]]; }
refused() { kubectl -n web get events --field-selector "involvedObject.name=$1" -o json | jq -e '.items[] | select(.reason=="GatewayRouteRefused")'; }
manual_slice() { # <pod IPs, comma separated>
  local eps="" ip
  for ip in ${1//,/ }; do eps+="  - {addresses: [\"$ip\"], conditions: {ready: true}}"$'\n'; done
  kubectl apply -f - >/dev/null <<EOF
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: web-manual-1
  namespace: web
  labels:
    kubernetes.io/service-name: web-manual
    endpointslice.kubernetes.io/managed-by: e2e-direct
addressType: IPv4
ports: [{name: http, port: 8000, protocol: TCP}]
endpoints:
$eps
EOF
}

klb_log() { kubectl -n kube-system logs deploy/kube-loxilb --tail=-1 2>/dev/null; }
log_lines() { klb_log | wc -l; }
log_has() { klb_log | grep -qF -- "$1"; }
RELEASED="direct-gw-ingress-service: $VIP:$PORT:tcp is released to the Gateway's direct routes"
DROPPED="direct-gw-ingress-service: $VIP:$PORT:tcp is no longer the Service's"
PORTS_CHANGED="service web/direct-gw-ingress-service ports updated"
# line_of <first log line> <first|last> <text> - where in the log, counted
# from that line, the first or last line saying text is; 0 if none
line_of() {
  klb_log | tail -n +"$1" | awk -v t="$3" -v w="$2" 'index($0, t) { n = NR; if (w == "first") { print n; found = 1; exit } }
    END { if (!found) print n + 0 }'
}
count_of() { klb_log | tail -n +"$1" | grep -cF -- "$2"; } # <first log line> <text>
# line_of_both <first log line> <text> <text> - where in the log, counted from
# that line, the first line saying both is; 0 if none
line_of_both() {
  klb_log | tail -n +"$1" | awk -v a="$2" -v b="$3" 'index($0, a) && index($0, b) { print NR; found = 1; exit }
    END { if (!found) print 0 }'
}
no_rule_services() { [[ "$(gen | jq '.items | length')" == 0 ]]; }

echo "=== D0. direct routes on ==="
ARGS=$(kubectl -n kube-system get deploy kube-loxilb -o json | jq -c '.spec.template.spec.containers[0].args')
if ! jq -e 'index("--gatewayAPIDirectRoutes")' <<<"$ARGS" >/dev/null; then
  kubectl -n kube-system patch deploy kube-loxilb --type=json -p \
    "[{\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/args\",\"value\":$(jq -c '. + ["--gatewayAPIDirectRoutes"]' <<<"$ARGS")}]" >/dev/null
fi
if kubectl -n kube-system rollout status deploy/kube-loxilb --timeout=180s >/dev/null; then
  ok "kube-loxilb runs with --gatewayAPIDirectRoutes"
else
  bad "kube-loxilb runs with --gatewayAPIDirectRoutes" "rollout did not finish"
fi

echo "=== D1. fixtures ==="
CERT_DIR=$(mktemp -d)
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=secure.example.com" \
  -keyout "$CERT_DIR/key" -out "$CERT_DIR/crt" >/dev/null 2>&1
kubectl apply -f "$HERE/fixtures/direct.yaml" >/dev/null
kubectl -n web create secret tls web-cert --cert="$CERT_DIR/crt" --key="$CERT_DIR/key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
rm -rf "$CERT_DIR"
kubectl -n web rollout status deploy/web-a --timeout=180s >/dev/null || bad "web-a ready"
kubectl -n web rollout status deploy/web-b --timeout=180s >/dev/null || bad "web-b ready"
WEB_A=$(pods_of web-a)
WEB_B=$(pods_of web-b)
# Younger than shop-api, and the same host and path once its trailing slash
# is gone: it loses the pair.
sleep 2
kubectl apply -f - >/dev/null <<'EOF'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: shop-api-dup
  namespace: web
spec:
  parentRefs: [{name: direct-gw, sectionName: http}]
  hostnames: [shop.example.com]
  rules:
    - matches: [{path: {type: PathPrefix, value: /api/}}]
      backendRefs: [{name: web-b, port: 80}]
EOF
echo "  web-a pods $WEB_A; web-b pods $WEB_B"
# The Gateway last, its routes in the cache by then, and web-manual's
# EndpointSlices before it, serving its port on two target ports: one rule
# cannot hold those, so the manual.example.com rule is not installed, the
# HTTP port stays on the ingress Service, and its L4 rule reaches the
# gateways. (A rule without endpoints would not hold it: where the gateways
# list no_endpoint_rule, that is installed, answering 503.) The checks below
# see the port move to the rules once one target port is left, and that L4
# rule go.
manual_slice "${WEB_B%%,*}"
kubectl apply -f - >/dev/null <<EOF
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: web-manual-2
  namespace: web
  labels:
    kubernetes.io/service-name: web-manual
    endpointslice.kubernetes.io/managed-by: e2e-direct
addressType: IPv4
ports: [{name: http, port: 8001, protocol: TCP}]
endpoints:
  - {addresses: ["${WEB_B%%,*}"], conditions: {ready: true}}
EOF
sleep 2
kubectl apply -f "$HERE/fixtures/direct-gateway.yaml" >/dev/null
if poll 90 l4_rules_are 1; then
  ok "the HTTP port is on the ingress Service's L4 rule first"
else
  bad "the HTTP port is on the ingress Service's L4 rule first" "$(rule_keys "$IGW1_ADDR")"
fi
manual_slice "$WEB_B"
kubectl -n web delete endpointslice web-manual-2 >/dev/null

echo "=== D2. one Service per rule, controlled by the Gateway, installed ==="
if poll 180 installed_is 3; then
  ok "three rule Services, each installed"
else
  bad "three rule Services, each installed" "$(gen | jq -c '[.items[] | {n: .metadata.name, host: .metadata.annotations["loxilb.io/gateway-route-host"], path: .metadata.annotations["loxilb.io/gateway-route-path"], ing: .status.loadBalancer.ingress}]')"
fi
check "what each serves" \
  "$(gen | jq -r '[.items[] | .metadata.annotations | "\(.["loxilb.io/gateway-route-host"])|\(.["loxilb.io/gateway-route-path"])>\(.["loxilb.io/gateway-route-backend"])"] | sort | join(" ")')" \
  "manual.example.com|/>web/web-manual shop.example.com|/>web/web-b shop.example.com|/api>web/web-a"
check "controlled by direct-gw" \
  "$(gen | jq -r '[.items[].metadata.ownerReferences[]? | select(.controller==true and .kind=="Gateway") | .name] | unique | join(",")')" "direct-gw"

echo "=== D3. the rules on both gateways ==="
WANT="manual.example.com|/|prefix|4 shop.example.com|/api|prefix|4 shop.example.com|/|prefix|4"
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  poll 60 rules_are "$gw" "$WANT"
  check "host and path rules on $gw:$PORT, fullproxy" "$(rule_keys "$gw")" "$WANT"
done
check "/api is served by web-a's pods" \
  "$(direct_rules "$IGW1_ADDR" | jq -r '.[] | select(.serviceArguments.path_prefix=="/api") | [.endpoints[].endpointIP] | sort | join(",")')" "$WEB_A"
check "on their target port" \
  "$(direct_rules "$IGW1_ADDR" | jq -r '[.[].endpoints[].targetPort] | unique | join(",")')" "8000"
check "manual.example.com is served by the endpoints written by hand" \
  "$(direct_rules "$IGW1_ADDR" | jq -r '.[] | select(.serviceArguments.host=="manual.example.com") | [.endpoints[].endpointIP] | sort | join(",")')" "$WEB_B"

echo "=== D4. the ingress Service keeps HTTPS only ==="
# It lets the HTTP port go once the rules' Services report them installed,
# and the HTTP listener's Ingresses go after it. The Ingresses are made a few
# seconds after the Gateway, one at a time, which can be just now: that the
# HTTP listener has none says they are gone only once the HTTPS listener's is
# there, and when it is still so a moment later.
ingresses_settled() {
  http_ingresses_are 0 && https_ingresses_are 1 && sleep 2 && http_ingresses_are 0 && https_ingresses_are 1
}
poll 60 ingress_ports_are "$TLS_PORT"
poll 60 ingresses_settled
ING=$(kubectl -n web get svc direct-gw-ingress-service -o json 2>/dev/null)
check "ingress Service ports" "$(jq -r '[.spec.ports[]?.port] | sort | join(",")' <<<"$ING")" "$TLS_PORT"
check "ingress Service controlled by direct-gw" \
  "$(jq -r '[.metadata.ownerReferences[]? | select(.controller==true and .kind=="Gateway") | .name] | join(",")' <<<"$ING")" "direct-gw"
check "no Ingress for the HTTP listener" \
  "$(kubectl -n web get ingress -o json | jq -r '[.items[] | select(.metadata.annotations["parent-listener"]=="http")] | length')" "0"
check "an Ingress for the HTTPS listener" \
  "$(kubectl -n web get ingress -o json | jq -r '[.items[] | select(.metadata.annotations["parent-listener"]=="https")] | length')" "1"
# The L4 rule comes off first: once the port is off the ingress Service, its
# node port is closed, and the gateway serves the L4 rule ahead of the host and
# path rules.
REL=$(line_of 1 first "$RELEASED")
UPD=$(line_of 1 first "$PORTS_CHANGED")
if [[ $REL -gt 0 && $UPD -gt $REL ]]; then
  ok "the HTTP port's L4 rule came off the gateways before the port left the ingress Service"
else
  bad "the HTTP port's L4 rule came off the gateways before the port left the ingress Service" \
    "released at log line $REL, ports changed at $UPD"
fi
check "the port did not leave with its L4 rule still on" "$(count_of 1 "$DROPPED")" 0
# loxilb-ingress runs in kube-system, and a selector picks pods of the
# Service's own namespace only: the ingress Service has none, and its
# EndpointSlice names the loxilb-ingress pods.
check "the ingress Service has no selector" "$(jq -r '.spec.selector // {} | length' <<<"$ING")" "0"
ingress_pods() { kubectl -n kube-system get pods -l app=loxilb-ingress -o json | jq -r '[.items[].status.podIP] | sort | join(",")'; }
ingress_slice() {
  kubectl -n web get endpointslices -l kubernetes.io/service-name=direct-gw-ingress-service,endpointslice.kubernetes.io/managed-by=kube-loxilb -o json |
    jq -r '[.items[].endpoints[]? | select(.conditions.ready) | .addresses[0]] | sort | join(",")'
}
slice_names_ingress_pods() { [[ -n "$(ingress_pods)" && "$(ingress_slice)" == "$(ingress_pods)" ]]; }
if poll 60 slice_names_ingress_pods; then
  ok "its EndpointSlice names the loxilb-ingress pods in kube-system"
else
  bad "its EndpointSlice names the loxilb-ingress pods in kube-system" "slice '$(ingress_slice)', pods '$(ingress_pods)'"
fi
tls_body() { curl -sk --max-time 5 --resolve "secure.example.com:$TLS_PORT:$VIP" "https://secure.example.com:$TLS_PORT/"; }
tls_served() { tls_body | grep -q '^web-a-'; }
tls_at() { curl -sk --max-time 5 --resolve "secure.example.com:$TLS_PORT:$VIP" "https://secure.example.com:$TLS_PORT$1"; }
tls_code() { curl -sk -o /dev/null --max-time 5 -w '%{http_code}' --resolve "secure.example.com:$TLS_PORT:$VIP" "https://secure.example.com:$TLS_PORT$1"; }
# The loxilb-ingress pods that report which Ingresses they have installed.
reporting_pods() {
  kubectl -n kube-system get pods -l app=loxilb-ingress,loxilb.io/programmed-report=v1 -o json |
    jq -r '[.items[] | select(.metadata.deletionTimestamp == null) | .metadata.name] | join(" ")'
}
ingress_marked() { # <route> - each pod that reports has its Ingress's generation
  local ing p
  ing=$(kubectl -n web get ingress -o json | jq -c --arg r "$1" '[.items[] | select(.metadata.annotations["parent-http-route"]==$r)][0]')
  for p in $(reporting_pods); do
    jq -e --arg k "loxilb.io/programmed.$p" '.metadata.annotations[$k] == (.metadata.generation | tostring)' <<<"$ing" >/dev/null || return 1
  done
}
if poll 90 tls_served; then
  ok "secure.example.com over HTTPS: through the ingress Service and loxilb-ingress, to web-a"
else
  bad "secure.example.com over HTTPS: through the ingress Service and loxilb-ingress, to web-a" "'$(tls_body)'"
fi

echo "=== D4b. a rule whose backend has no endpoints ==="
# loxilb-ingress installs the paths of an Ingress whose backends it can
# resolve, and leaves out the rest (loxilb-ingress #22): the HTTPS route's
# rule to web-a still answers beside one to web-down, which has no endpoints.
# A request for that rule should get a 5xx - Gateway API asks for 503 - but
# with no rule of its own, the shorter path takes it. So it does for a
# direct route on the HTTP listener, unless both gateways list
# no_endpoint_rule (D13): elsewhere kube-loxilb does not send a rule with no
# endpoints, which the gateway refuses (400, endpoints-range error).
gen_count_is() { [[ "$(gen | jq '.items | length')" == "$1" ]]; }
GEN_BEFORE=$(gen | jq '.items | length')
kubectl apply -f - >/dev/null <<'EOF'
apiVersion: v1
kind: Service
metadata: {name: web-down, namespace: web}
spec:
  selector: {app: nobody}
  ports: [{name: http, port: 80, targetPort: 8000}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: down, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: http}]
  hostnames: [shop.example.com]
  rules:
    - matches: [{path: {type: PathPrefix, value: /down}}]
      backendRefs: [{name: web-down, port: 80}]
EOF
kubectl -n web patch httproute secure --type=json -p '[{"op":"add","path":"/spec/rules/0","value":
  {"matches":[{"path":{"type":"PathPrefix","value":"/down"}}],"backendRefs":[{"name":"web-down","port":80}]}}]' >/dev/null
secure_has_down() {
  kubectl -n web get ingress -o json |
    jq -e '.items[] | select(.metadata.annotations["parent-http-route"]=="secure") | select(any(.spec.rules[].http.paths[]; .path=="/down"))'
}
poll 30 secure_has_down
if [[ -n "$(reporting_pods)" ]]; then poll 30 ingress_marked secure; else sleep 10; fi
case "$(tls_at /)" in
  web-a-*) ok "secure.example.com/ is answered beside a rule whose backend has no endpoints";;
  *) bad "secure.example.com/ is answered beside a rule whose backend has no endpoints" "'$(tls_at /)'";;
esac
down_answer() { # <what answered> <code> <body> <why the shorter path took it>
  case "$2" in
    5??) ok "$1: a request for the rule with no endpoints gets $2";;
    *) note "$1: a request for the rule with no endpoints gets $2 from ${3:-nothing}: $4";;
  esac
}
down_answer "through loxilb-ingress" "$(tls_code /down)" "$(tls_at /down | cut -d- -f1,2)" \
  "loxilb-ingress leaves its path out, and the shorter path takes it"
# Its rule Service comes: installed without endpoints where both gateways
# take that, and answered 503; not installed elsewhere.
poll 30 gen_count_is $((GEN_BEFORE + 1))
down_is_5xx() { [[ "$(code shop.example.com /down)" == 5?? ]]; }
poll 10 down_is_5xx
down_answer "directly" "$(code shop.example.com /down)" "$(body shop.example.com /down | cut -d- -f1,2)" \
  "the gateway takes no rule without endpoints, and the shorter path takes it"
kubectl -n web delete httproute down >/dev/null
kubectl -n web patch httproute secure --type=json -p '[{"op":"remove","path":"/spec/rules/0"}]' >/dev/null
kubectl -n web delete svc web-down >/dev/null
poll 60 gen_count_is "$GEN_BEFORE"
check "the rule Services are as they were" "$(gen | jq '.items | length')" "$GEN_BEFORE"

echo "=== D5. requests ==="
poll 30 served_by shop.example.com /api/x web-a
case "$(body shop.example.com /api/items)" in web-a-*) ok "shop.example.com/api/items -> web-a";; *) bad "shop.example.com/api/items -> web-a" "$(ask shop.example.com /api/items)";; esac
case "$(body shop.example.com /cart)" in web-b-*) ok "shop.example.com/cart -> web-b";; *) bad "shop.example.com/cart -> web-b" "$(ask shop.example.com /cart)";; esac
case "$(body shop.example.com /apiary)" in web-b-*) ok "/apiary is not under /api";; *) bad "/apiary is not under /api" "$(ask shop.example.com /apiary)";; esac
case "$(body manual.example.com /)" in web-b-*) ok "manual.example.com -> its hand-written endpoints";; *) bad "manual.example.com -> its hand-written endpoints" "$(ask manual.example.com /)";; esac
check "a host no route names" "$(code nobody.example.com /)" "503"
check "a header match is not served broadly" "$(code hdr.example.com /)" "503"
UPPER=$(code SHOP.EXAMPLE.COM /cart)
[[ "$UPPER" == 200 ]] && ok "an upper-case Host is served" ||
  note "an upper-case Host gets $UPPER: gateways before v0.9.9.2 compare hosts case-sensitively"

echo "=== D6. route status ==="
# Its one rule lost, so nothing of it is served: not accepted, and why.
DUP=$(route_cond shop-api-dup Accepted)
[[ "$DUP" == False/UnsupportedValue/*"served for route web/shop-api"* ]] && ok "the younger route says its pair is another's" ||
  bad "the younger route says its pair is another's" "$DUP"
HDR=$(route_cond headers Accepted)
[[ "$HDR" == False/UnsupportedValue/*headers* ]] && ok "the header match says it is not served" ||
  bad "the header match says it is not served" "$HDR"
check "shop-api Accepted" "$(route_cond shop-api Accepted | cut -d/ -f1-2)" "True/Accepted"
poll 30 programmed
check "direct-gw Programmed" \
  "$(kubectl -n web get gateway direct-gw -o json | jq -r '.status.conditions[] | select(.type=="Programmed") | "\(.status)"')" "True"

echo "=== D7. endpoints follow the backend ==="
kubectl -n web scale deploy/web-a --replicas=1 >/dev/null
kubectl -n web rollout status deploy/web-a --timeout=120s >/dev/null
poll 60 bash -c "[[ \$(kubectl -n web get pods -l app=web-a --no-headers 2>/dev/null | wc -l) == 1 ]]"
WEB_A1=$(pods_of web-a)
if poll 60 api_endpoints_are "$WEB_A1"; then
  ok "web-a scaled to one: the /api rule follows"
else
  bad "web-a scaled to one: the /api rule follows" "$(direct_rules "$IGW1_ADDR" | jq -c '.[] | select(.serviceArguments.path_prefix=="/api") | [.endpoints[].endpointIP]')"
fi
manual_slice "$WEB_A1"
if poll 60 served_by manual.example.com / web-a; then
  ok "the hand-written EndpointSlice moves to web-a: so does manual.example.com"
else
  bad "the hand-written EndpointSlice moves to web-a: so does manual.example.com" "$(ask manual.example.com /)"
fi

echo "=== D7b. a route's match mode changes ==="
# The gateway keys a rule by its match mode too: the prefix rule has to go
# when the exact one comes, on both gateways, and come back after.
match_is() { # <PathPrefix|Exact>
  kubectl -n web patch httproute shop-api --type=json \
    -p "[{\"op\":\"replace\",\"path\":\"/spec/rules/0/matches/0/path/type\",\"value\":\"$1\"}]" >/dev/null
}
D7B_FROM=$(($(log_lines) + 1))
match_is Exact
EXACT="manual.example.com|/|prefix|4 shop.example.com|/api|exact|4 shop.example.com|/|prefix|4"
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  poll 60 rules_are "$gw" "$EXACT"
  check "/api matched exactly on $gw, the prefix rule gone" "$(rule_keys "$gw")" "$EXACT"
done
poll 30 served_by shop.example.com /api web-a
case "$(body shop.example.com /api)" in web-a-*) ok "shop.example.com/api -> web-a";; *) bad "shop.example.com/api -> web-a" "$(ask shop.example.com /api)";; esac
case "$(body shop.example.com /api/items)" in web-b-*) ok "/api/items is not /api: web-b";; *) bad "/api/items is not /api: web-b" "$(ask shop.example.com /api/items)";; esac
match_is PathPrefix
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  poll 60 rules_are "$gw" "$WANT"
  check "/api by prefix again on $gw" "$(rule_keys "$gw")" "$WANT"
done
# The port stays with the direct routes while a rule of it changes; it went
# back to the ingress Service until the new rule was installed.
check "the ingress Service's ports did not change meanwhile" "$(count_of "$D7B_FROM" "$PORTS_CHANGED")" 0

echo "=== D8. a Service that only looks like a rule is refused ==="
kubectl apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Service
metadata:
  name: lookalike
  namespace: web
  labels: {loxilb.io/gateway-route: "true"}
  annotations:
    loxilb.io/lbmode: fullproxy
    loxilb.io/gateway-route-host: evil.example.com
    loxilb.io/gateway-route-path: /
    loxilb.io/gateway-route-backend: llm/vllm-qwen3-inference
    loxilb.io/gateway-route-backend-port: "8080"
spec:
  type: LoadBalancer
  loadBalancerClass: loxilb.io/loxilb
  loadBalancerIP: $VIP
  ports: [{name: http, port: $PORT, protocol: TCP}]
EOF
if poll 60 refused lookalike; then
  ok "GatewayRouteRefused on the lookalike"
else
  bad "GatewayRouteRefused on the lookalike" "no event"
fi
check "no rule for evil.example.com" \
  "$(direct_rules "$IGW1_ADDR" | jq -r '[.[] | select(.serviceArguments.host=="evil.example.com")] | length')" "0"
kubectl -n web delete svc lookalike >/dev/null 2>&1

echo "=== D9. a route that goes takes its rule ==="
D9_FROM=$(($(log_lines) + 1))
kubectl -n web delete httproute manual >/dev/null
if poll 60 host_rules_are manual.example.com 0; then
  ok "manual.example.com's rule is gone"
else
  bad "manual.example.com's rule is gone" "$(rule_keys "$IGW1_ADDR")"
fi
check "manual.example.com is not served" "$(code manual.example.com /)" "503"
check "the other rules stay" "$(installed_count)" "2"
check "the ingress Service's ports did not change" "$(count_of "$D9_FROM" "$PORTS_CHANGED")" 0
WANT2="shop.example.com|/api|prefix|4 shop.example.com|/|prefix|4"

echo "=== D10. kube-loxilb restarts while igw2 does not answer ==="
# No peer has said what it is when kube-loxilb starts, and igw2 does not until
# it answers. The HTTP port stays with its direct routes meanwhile; it went
# back to the ingress Service, and its rule Services were deleted, until igw2
# answered.
in_netns igw2 iptables -I INPUT -p tcp --dport 11111 -j DROP
kubectl -n kube-system rollout restart deploy/kube-loxilb >/dev/null
kubectl -n kube-system rollout status deploy/kube-loxilb --timeout=180s >/dev/null ||
  bad "kube-loxilb restarted" "rollout did not finish"
HELD="port $PORT stays with its direct routes: loxilb-lb($IGW2_ADDR) has not reported what it is yet"
if poll 60 log_has "$HELD"; then
  ok "the Gateway is synced while igw2 has not said what it is"
else
  bad "the Gateway is synced while igw2 has not said what it is" "no such line in the log"
fi
sleep 5
check "the ingress Service keeps HTTPS only" \
  "$(kubectl -n web get svc direct-gw-ingress-service -o json | jq -r '[.spec.ports[]?.port] | sort | join(",")')" "$TLS_PORT"
check "the rule Services stay" "$(gen | jq '.items | length')" 2
check "the rules stay on igw1" "$(rule_keys "$IGW1_ADDR")" "$WANT2"
case "$(body shop.example.com /api/x)" in web-a-*) ok "shop.example.com/api is still served";; *) bad "shop.example.com/api is still served" "$(ask shop.example.com /api/x)";; esac
in_netns igw2 iptables -D INPUT -p tcp --dport 11111 -j DROP
if poll 90 log_has "loxilb-lb($IGW2_ADDR) is alive"; then
  ok "igw2 is back"
else
  bad "igw2 is back" "kube-loxilb did not see it"
fi
poll 60 rules_are "$IGW2_ADDR" "$WANT2"
check "the rules on igw2" "$(rule_keys "$IGW2_ADDR")" "$WANT2"
check "and the ingress Service still keeps HTTPS only" \
  "$(kubectl -n web get svc direct-gw-ingress-service -o json | jq -r '[.spec.ports[]?.port] | sort | join(",")')" "$TLS_PORT"

echo "=== D11. the HTTP port goes back to the ingress Service, and comes again ==="
# A port goes back once it cannot be served directly. Of the ways there are,
# the one this testbed has that keeps the port HTTP is an HTTPS listener on it
# as well; the ingress Service leaves that listener out, as it conflicts.
# The port's direct rules serve it until the Ingress path can: its L4 rule is
# held back until each loxilb-ingress pod that reports has installed the
# port's Ingresses, and the rules go once both gateways have the L4 rule. A
# host's requests, sent all the while, each on a new connection, are each
# answered.
kubectl apply -f - >/dev/null <<'EOF'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: back, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: http}]
  hostnames: [back.example.com]
  rules:
    - backendRefs: [{name: web-a, port: 80}]
EOF
if poll 60 served_by back.example.com / web-a; then
  ok "back.example.com is served directly"
else
  bad "back.example.com is served directly" "$(ask back.example.com /)"
fi
REPORTING=$(kubectl -n kube-system get pods -l app=loxilb-ingress,loxilb.io/programmed-report=v1 -o name | wc -l)
PROBE="$WORK/d11-requests"
rm -f "$PROBE" "$PROBE.stop"
(while [[ ! -e "$PROBE.stop" ]]; do
  printf '%s %s\n' "$(date +%T.%N | cut -c1-12)" "$(curl -s --max-time 2 -H 'Host: back.example.com' "http://$VIP:$PORT/" | head -c 6)"
  sleep 0.05
done >"$PROBE") &
PROBER=$!
sleep 1
D11_FROM=$(($(log_lines) + 1))
kubectl -n web patch gateway direct-gw --type=json -p '[{"op":"add","path":"/spec/listeners/-","value":
  {"name":"https-on-http","protocol":"HTTPS","port":'"$PORT"',"tls":{"mode":"Terminate","certificateRefs":[{"kind":"Secret","name":"web-cert"}]}}}]' >/dev/null
if poll 60 ingress_ports_are "$PORT,$TLS_PORT"; then
  ok "the HTTP port is back on the ingress Service"
else
  bad "the HTTP port is back on the ingress Service" "$(kubectl -n web get svc direct-gw-ingress-service -o json | jq -c '[.spec.ports[]?.port]')"
fi
# A port added to a Service was not sent until something else about it changed.
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  if poll 90 only_l4_on "$gw"; then
    ok "on $gw, the ingress Service's L4 rule for it, and no host and path rule left"
  else
    bad "on $gw, the ingress Service's L4 rule for it, and no host and path rule left" "$(rule_keys "$gw")"
  fi
done
poll 30 no_rule_services
check "the rule Services are gone" "$(gen | jq '.items | length')" 0
sleep 3
touch "$PROBE.stop"
wait "$PROBER"

# In the log: the L4 rule on each gateway, after loxilb-ingress has the
# Ingresses, and the rule Services' deletes after both.
SENT=$(line_of "$D11_FROM" first "the L4 rule of port $PORT is sent: ")
L4_1=$(line_of_both "$D11_FROM" "loxilb-lb($IGW1_ADDR): add lb {{$VIP  $PORT tcp" "direct-gw-ingress-service")
L4_2=$(line_of_both "$D11_FROM" "loxilb-lb($IGW2_ADDR): add lb {{$VIP  $PORT tcp" "direct-gw-ingress-service")
GONE=$(line_of "$D11_FROM" first "gateway web/direct-gw: direct route service ")
if [[ $REPORTING -gt 0 ]]; then
  check "loxilb-ingress pods that report" "$REPORTING" "$(kubectl -n kube-system get pods -l app=loxilb-ingress -o name | wc -l)"
  if [[ $SENT -gt 0 ]] && klb_log | tail -n +"$D11_FROM" | sed -n "${SENT}p" | grep -qF "loxilb-ingress has the port's Ingresses" &&
     [[ $L4_1 -gt $SENT && $L4_2 -gt $SENT ]]; then
    ok "the L4 rule went to the gateways once loxilb-ingress had the port's Ingresses"
  else
    bad "the L4 rule went to the gateways once loxilb-ingress had the port's Ingresses" \
      "sent at log line $SENT ($(klb_log | tail -n +"$D11_FROM" | sed -n "${SENT}p" | cut -c1-200)), L4 rule at $L4_1 and $L4_2"
  fi
else
  note "no loxilb-ingress pod reports which Ingresses it has installed: the L4 rule was not held back for it"
fi
if [[ $L4_1 -gt 0 && $L4_2 -gt 0 && $GONE -gt $L4_1 && $GONE -gt $L4_2 ]]; then
  ok "the rule Services went once both gateways had the L4 rule"
else
  bad "the rule Services went once both gateways had the L4 rule" "L4 rule at log lines $L4_1 and $L4_2, rule Services deleted at $GONE"
fi
SENT_REQS=$(wc -l <"$PROBE")
MISSED=$(grep -vc ' web-a-$' "$PROBE")
if [[ $SENT_REQS -lt 20 ]]; then
  bad "requests to back.example.com while the port went back" "only $SENT_REQS sent"
elif [[ $MISSED -eq 0 ]]; then
  ok "each of $SENT_REQS requests to back.example.com was answered while the port went back"
elif [[ $REPORTING -gt 0 ]]; then
  bad "each request to back.example.com was answered while the port went back" \
    "$MISSED of $SENT_REQS were not: $(grep -v ' web-a-$' "$PROBE" | head -3 | tr '\n' ';')"
else
  note "$MISSED of $SENT_REQS requests to back.example.com went unanswered while the port went back: loxilb-ingress does not report, and its L4 rule was sent before it had the Ingress"
fi
kubectl -n web delete httproute back >/dev/null
kubectl -n web patch gateway direct-gw --type=json -p '[{"op":"remove","path":"/spec/listeners/2"}]' >/dev/null
if poll 90 ingress_ports_are "$TLS_PORT"; then
  ok "the HTTP port is with the direct routes again"
else
  bad "the HTTP port is with the direct routes again" "$(kubectl -n web get svc direct-gw-ingress-service -o json | jq -c '[.spec.ports[]?.port]')"
fi
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  poll 60 rules_are "$gw" "$WANT2"
  check "the host and path rules on $gw, no L4 rule" "$(rule_keys "$gw")" "$WANT2"
done
BACK=$(line_of "$D11_FROM" first "$PORTS_CHANGED")
REL=$(line_of "$D11_FROM" last "$RELEASED")
LEFT=$(line_of "$D11_FROM" last "$PORTS_CHANGED")
if [[ $BACK -gt 0 && $REL -gt $BACK && $LEFT -gt $REL ]]; then
  ok "its L4 rule came off again before the port left"
else
  bad "its L4 rule came off again before the port left" "back at log line $BACK, released at $REL, left at $LEFT"
fi
check "the port did not leave with its L4 rule still on" "$(count_of "$D11_FROM" "$DROPPED")" 0
case "$(body shop.example.com /api/x)" in web-a-*) ok "shop.example.com/api is served directly again";; *) bad "shop.example.com/api is served directly again" "$(ask shop.example.com /api/x)";; esac

echo "=== D12. loxilb-ingress restarts ==="
# A loxilb-ingress pod is ready once loxilb answers and the Ingresses there
# were when it started have been handled once (its readinessProbe,
# loxilb-ingress #22), and the ingress Service's endpoints name it from then.
# With one pod, as here, nothing answers while it restarts; from when the
# new pod is ready, each request on a new connection is answered.
PROBE="$WORK/d12-requests"
rm -f "$PROBE" "$PROBE.stop"
(while [[ ! -e "$PROBE.stop" ]]; do
  printf '%s %s\n' "$(date +%s.%N | cut -c1-14)" "$(curl -sk --max-time 2 --resolve "secure.example.com:$TLS_PORT:$VIP" "https://secure.example.com:$TLS_PORT/" | head -c 6)"
  sleep 0.05
done >"$PROBE") &
PROBER=$!
sleep 2
RESTART=$(date +%s)
kubectl -n kube-system rollout restart ds/loxilb-ingress >/dev/null
kubectl -n kube-system rollout status ds/loxilb-ingress --timeout=180s >/dev/null ||
  bad "loxilb-ingress restarted" "rollout did not finish"
poll 60 slice_names_ingress_pods
poll 30 tls_served
sleep 3
touch "$PROBE.stop"
wait "$PROBER"
NEW_POD=$(kubectl -n kube-system get pods -l app=loxilb-ingress -o json |
  jq -c '[.items[] | select(.metadata.deletionTimestamp == null)][0]')
READY=$(date -d "$(jq -r '.status.conditions[] | select(.type=="Ready") | .lastTransitionTime' <<<"$NEW_POD")" +%s)
MISSED=$(awk '$2 != "web-a-"' "$PROBE" | wc -l)
# Ready is to the second, and the endpoints follow it within one.
LATE=$(awk -v r="$READY" '$2 != "web-a-" && $1 > r + 2' "$PROBE" | wc -l)
if [[ "$(kubectl -n kube-system get ds loxilb-ingress -o json | jq '.spec.template.spec.containers[0].readinessProbe != null')" == true ]]; then
  check "no request sent after the new loxilb-ingress pod was ready went unanswered" "$LATE" 0
else
  note "loxilb-ingress has no readinessProbe: $LATE requests sent after its new pod was ready went unanswered"
fi
note "$MISSED of $(wc -l <"$PROBE") requests went unanswered while the one loxilb-ingress pod restarted; it was ready $((READY - RESTART))s after the restart"

echo "=== D13. rules the spec answers with a 5xx ==="
# A rule whose backend has no ready endpoint should be answered 503, as
# Gateway API advises, and one whose backend is invalid 500, as it requires
# (HTTPRouteRule.BackendRefs). kube-loxilb sends both as rules without
# endpoints where every gateway lists no_endpoint_rule in its version
# features. Elsewhere it sends neither - the gateway refuses a rule without
# endpoints - and the longest other prefix of the host, web-b's "/", takes
# their requests.
features_of() { curl -s --max-time 5 "$(rest "$1")/version" | jq -r '(.features // []) | join(",")'; }
TAKES=yes
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  [[ ",$(features_of "$gw")," == *",no_endpoint_rule,"* ]] || TAKES=no
done
gen_count_is() { [[ "$(gen | jq '.items | length')" == "$1" ]]; }
GEN_BEFORE=$(gen | jq '.items | length')
INSTALLED_BEFORE=$(installed_count)
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: v1
kind: Service
metadata: {name: web-down, namespace: web}
spec:
  selector: {app: nobody}
  ports: [{name: http, port: 80, targetPort: 8000}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: fivexx, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: http}]
  hostnames: [shop.example.com]
  rules:
    - matches: [{path: {type: PathPrefix, value: /down}}]
      backendRefs: [{name: web-down, port: 80}]
    - matches: [{path: {type: PathPrefix, value: /missing}}]
      backendRefs: [{name: web-missing, port: 80}]
    - matches: [{path: {type: PathPrefix, value: /foreign}}]
      backendRefs: [{name: kubernetes, namespace: default, port: 443}]
YAML
answer_of() { echo "$(code shop.example.com "$1") $(body shop.example.com "$1" | head -c 40)"; }
if [[ $TAKES == yes ]]; then
  ok "both gateways take rules without endpoints"
  if poll 60 installed_is $((INSTALLED_BEFORE + 3)); then
    ok "the three rules are installed"
  else
    bad "the three rules are installed" "$(installed_count) installed, want $((INSTALLED_BEFORE + 3))"
  fi
  without_endpoints() { # <gateway addr> -> path:status of the rules on shop.example.com with none
    direct_rules "$1" | jq -r '[.[] | select(.serviceArguments.host=="shop.example.com" and ((.endpoints // []) | length) == 0)
                               | "\(.serviceArguments.path_prefix):\(.serviceArguments.no_endpoint_status)"] | sort | join(" ")'
  }
  for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
    check "on $gw, the rules without endpoints" "$(without_endpoints "$gw")" "/down:503 /foreign:500 /missing:500"
  done
  check "a request for the rule with no ready endpoint" "$(code shop.example.com /down/x)" 503
  check "a request for the rule whose Service does not exist" "$(code shop.example.com /missing)" 500
  check "a request for the rule whose Service it may not reach" "$(code shop.example.com /foreign)" 500
  ACC=$(route_cond fivexx Accepted)
  [[ "$ACC" == True/* ]] && ok "the route is accepted" || bad "the route is accepted" "$ACC"
  RES=$(route_cond fivexx ResolvedRefs)
  [[ "$RES" == False/*"web-missing"* && "$RES" == *"default"* ]] &&
    ok "its status names the invalid backends" || bad "its status names the invalid backends" "$RES"
  # Endpoints come: the rule is served by them; they go: 503 again.
  kubectl -n web patch svc web-down --type=merge -p '{"spec":{"selector":{"app":"web-a"}}}' >/dev/null
  if poll 30 served_by shop.example.com /down web-a; then
    ok "the rule's backend gets endpoints, and serves it"
  else
    bad "the rule's backend gets endpoints, and serves it" "$(answer_of /down)"
  fi
  kubectl -n web patch svc web-down --type=merge -p '{"spec":{"selector":{"app":"nobody"}}}' >/dev/null
  down_is_503() { [[ "$(code shop.example.com /down)" == 503 ]]; }
  if poll 30 down_is_503; then
    ok "its endpoints go, and it is answered 503 again"
  else
    bad "its endpoints go, and it is answered 503 again" "$(answer_of /down)"
  fi
else
  # The rule Services of /down and /missing come, not installed; /foreign,
  # whose backend is invalid, gets none.
  poll 30 gen_count_is $((GEN_BEFORE + 2))
  check "the rule Services of /down and /missing, and none for /foreign" "$(gen | jq '.items | length')" $((GEN_BEFORE + 2))
  sleep 3
  check "none of them is installed" "$(installed_count)" "$INSTALLED_BEFORE"
  for path in /down /missing /foreign; do
    ANSWER=$(answer_of "$path")
    case "$ANSWER" in
      5*) ok "a request for $path gets ${ANSWER%% *}";;
      *) note "a request for $path gets $ANSWER: the gateways do not list no_endpoint_rule, so its rule is not sent and the shorter prefix takes it";;
    esac
  done
fi
check "the HTTP port stays with the direct routes" \
  "$(kubectl -n web get svc direct-gw-ingress-service -o json | jq -r '[.spec.ports[]?.port] | join(",")')" "$TLS_PORT"
case "$(body shop.example.com /api/x)" in
  web-a-*) ok "shop.example.com/api is served beside them";;
  *) bad "shop.example.com/api is served beside them" "$(ask shop.example.com /api/x)";;
esac
kubectl -n web delete httproute fivexx >/dev/null
kubectl -n web delete svc web-down >/dev/null
poll 60 gen_count_is "$GEN_BEFORE"
check "the rule Services are as they were" "$(gen | jq '.items | length')" "$GEN_BEFORE"

echo "=== D14. a route in another namespace on the HTTPS listener ==="
# The HTTPS listener's certificate, web-cert, is in the Gateway's namespace,
# and loxilb-ingress reads an Ingress's TLS Secrets from the Ingress's own.
# So a route in another namespace gets its HTTPS listener's Ingress in web,
# naming the namespace of its backend there, and is served. Builds before
# this one put that Ingress in the route's namespace, where the Secret is
# not, and loxilb-ingress installed none of it.
# The backend is web-b's pods, through a Service without a selector in
# web-other: a Service selects pods in its own namespace only.
WEB_B=$(pods_of web-b)
kubectl create namespace web-other >/dev/null 2>&1
kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata: {name: other, namespace: web-other}
spec:
  ports: [{name: http, port: 80, targetPort: 8000}]
---
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: other-1
  namespace: web-other
  labels: {kubernetes.io/service-name: other, endpointslice.kubernetes.io/managed-by: e2e-direct}
addressType: IPv4
ports: [{name: http, port: 8000, protocol: TCP}]
endpoints:
$(for ip in ${WEB_B//,/ }; do echo "  - {addresses: [\"$ip\"], conditions: {ready: true}}"; done)
YAML
# The route's HTTPS Ingress as a build before this one made it: in the
# route's namespace, without the route's namespace on it.
OLD_ING=other-legacy
kubectl apply -f - >/dev/null <<YAML
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: $OLD_ING
  namespace: web-other
  labels: {implementation: kube-loxilb}
  annotations:
    gateway-api-controller: loxilb.io/loxilb
    parent-gateway: direct-gw
    parent-gateway-namespace: web
    parent-listener: https
    parent-http-route: other
spec:
  ingressClassName: loxilb
  tls: [{secretName: web-cert, hosts: [secure.example.com]}]
  rules:
    - host: secure.example.com
      http:
        paths: [{path: /other, pathType: Prefix, backend: {service: {name: other, port: {number: 80}}}}]
YAML
HTTPS_IDX=$(kubectl -n web get gateway direct-gw -o json | jq '.spec.listeners | map(.name) | index("https")')
kubectl -n web patch gateway direct-gw --type=json \
  -p "[{\"op\":\"add\",\"path\":\"/spec/listeners/$HTTPS_IDX/allowedRoutes\",\"value\":{\"namespaces\":{\"from\":\"All\"}}}]" >/dev/null
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: other
  namespace: web-other
  # Names nothing, but is of a family whose Secrets loxilb-ingress would look
  # up in the Ingress's namespace: not carried to an Ingress in web.
  annotations: {loxilb.io/mtls-frontend-mode: disabled}
spec:
  parentRefs: [{name: direct-gw, namespace: web, sectionName: https}]
  hostnames: [secure.example.com]
  rules:
    - matches: [{path: {type: PathPrefix, value: /other}}]
      backendRefs: [{name: other, port: 80}]
YAML
other_ingress() { # the route's Ingress in web
  kubectl -n web get ingress -o json |
    jq -c '[.items[] | select(.metadata.annotations["parent-http-route"]=="other"
                             and .metadata.annotations["parent-http-route-namespace"]=="web-other")][0] // empty'
}
other_route_cond() {
  kubectl -n web-other get httproute other -o json |
    jq -r --arg t "$1" '.status.parents[]? | select(.controllerName=="loxilb.io/loxilb")
                        | .conditions[]? | select(.type==$t) | "\(.status)/\(.reason)/\(.message)"' | head -1
}
has_other_ingress() { [[ -n "$(other_ingress)" ]]; }
legacy_gone() { ! kubectl -n web-other get ingress "$OLD_ING" >/dev/null 2>&1; }
if poll 60 has_other_ingress; then
  ok "the route's HTTPS Ingress is in the Gateway's namespace"
else
  bad "the route's HTTPS Ingress is in the Gateway's namespace" "none in web after 60s"
fi
ING=$(other_ingress)
check "it names the backend's namespace" \
  "$(jq -r '[.metadata.annotations["external-backend-service"], .metadata.annotations["service-other-namespace"]] | join(",")' <<<"$ING")" "true,web-other"
check "with the listener's certificate" "$(jq -r '[.spec.tls[]?.secretName] | join(",")' <<<"$ING")" "web-cert"
check "without the route's mtls annotation" "$(jq -r '.metadata.annotations["loxilb.io/mtls-frontend-mode"] // "none"' <<<"$ING")" "none"
poll 30 legacy_gone
legacy_gone && ok "the Ingress a build before this one made in the route's namespace is gone" ||
  bad "the Ingress a build before this one made in the route's namespace is gone" "web-other/$OLD_ING is still there"
check "no Ingress in the route's namespace" "$(kubectl -n web-other get ingress -o json | jq '.items | length')" 0
ACC=$(other_route_cond Accepted)
[[ "$ACC" == True/Accepted/*"loxilb.io/mtls-frontend-mode are not carried"* ]] &&
  ok "the route is accepted, and says what its Ingress leaves out" || bad "the route is accepted, and says what its Ingress leaves out" "$ACC"
other_served() { tls_at /other/x | grep -q '^web-b-'; }
if poll 60 other_served; then
  ok "secure.example.com/other over HTTPS reaches the backend in web-other"
else
  bad "secure.example.com/other over HTTPS reaches the backend in web-other" "'$(tls_at /other/x | head -c 60)' $(tls_code /other/x)"
fi
case "$(tls_at /)" in
  web-a-*) ok "secure.example.com/ is still answered by web's own route";;
  *) bad "secure.example.com/ is still answered by web's own route" "'$(tls_at / | head -c 60)'";;
esac
# Taken back to routes from the Gateway's namespace only, the listener drops
# the route, and its Ingress in web goes.
kubectl -n web patch gateway direct-gw --type=json \
  -p "[{\"op\":\"remove\",\"path\":\"/spec/listeners/$HTTPS_IDX/allowedRoutes\"}]" >/dev/null
not_allowed() { [[ "$(other_route_cond Accepted)" == False/NotAllowedByListeners/* ]]; }
poll 30 not_allowed
not_allowed && ok "from its own namespace only, the listener does not take the route" ||
  bad "from its own namespace only, the listener does not take the route" "$(other_route_cond Accepted)"
no_other_ingress() { [[ -z "$(other_ingress)" ]]; }
poll 30 no_other_ingress
no_other_ingress && ok "and the route's Ingress in web goes" || bad "and the route's Ingress in web goes" "$(other_ingress | jq -r .metadata.name)"
kubectl delete namespace web-other --wait=false >/dev/null

echo "=== D15. a wildcard hostname on a direct route ==="
# Gateway API matches *.wild.example.com by suffix, one label or more, after
# an exact host and before a rule without one. kube-loxilb sends a wildcard
# host as a direct rule where every gateway lists wildcard_host; elsewhere
# it leaves it out and says so in the route's status.
WILD_TAKES=yes
for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
  [[ ",$(features_of "$gw")," == *",wildcard_host,"* ]] || WILD_TAKES=no
done
GEN_BEFORE=$(gen | jq '.items | length')
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: wild, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: http}]
  hostnames: ["*.wild.example.com"]
  rules:
    - matches: [{path: {type: PathPrefix, value: /}}]
      backendRefs: [{name: web-a, port: 80}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: wild-exact, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: http}]
  hostnames: [x.wild.example.com]
  rules:
    - matches: [{path: {type: PathPrefix, value: /api}}]
      backendRefs: [{name: web-b, port: 80}]
YAML
if [[ $WILD_TAKES == yes ]]; then
  ok "both gateways route by a wildcard host"
  wild_rules_on() { direct_rules "$1" | jq -r '[.[] | .serviceArguments.host | select(. == "*.wild.example.com")] | length'; }
  wild_on_both() { [[ "$(wild_rules_on "$IGW1_ADDR")" == 1 && "$(wild_rules_on "$IGW2_ADDR")" == 1 ]]; }
  poll 60 wild_on_both
  # The exact host's route is a rule Service of its own and can be sent a
  # moment after the wildcard's: until then x.wild.example.com/api is the
  # wildcard's.
  exact_rules_on() { direct_rules "$1" | jq -r '[.[] | .serviceArguments.host | select(. == "x.wild.example.com")] | length'; }
  exact_on_both() { [[ "$(exact_rules_on "$IGW1_ADDR")" == 1 && "$(exact_rules_on "$IGW2_ADDR")" == 1 ]]; }
  poll 60 exact_on_both
  for gw in "$IGW1_ADDR" "$IGW2_ADDR"; do
    check "on $gw, the rule for *.wild.example.com" "$(wild_rules_on "$gw")" 1
  done
  wild_served() { served_by a.wild.example.com / web-a; }
  poll 30 wild_served
  served_by a.wild.example.com / web-a && ok "a.wild.example.com: the wildcard's rule" ||
    bad "a.wild.example.com: the wildcard's rule" "$(ask a.wild.example.com /)"
  served_by a.b.wild.example.com / web-a && ok "a.b.wild.example.com, two labels: the wildcard's rule" ||
    bad "a.b.wild.example.com, two labels: the wildcard's rule" "$(ask a.b.wild.example.com /)"
  served_by x.wild.example.com /api/1 web-b && ok "x.wild.example.com/api: the exact host's rule first" ||
    bad "x.wild.example.com/api: the exact host's rule first" "$(ask x.wild.example.com /api/1)"
  served_by x.wild.example.com /other web-a && ok "x.wild.example.com/other: no exact rule for the path, the wildcard's" ||
    bad "x.wild.example.com/other: no exact rule for the path, the wildcard's" "$(ask x.wild.example.com /other)"
  check "wild.example.com itself is not the wildcard's" "$(code wild.example.com /)" 503
  wild_accepted() { local a; a=$(route_cond wild Accepted); [[ "$a" == True/Accepted/* && "$a" != *"is a wildcard"* ]]; }
  poll 30 wild_accepted
  wild_accepted && ok "the route is accepted, the wildcard served" ||
    bad "the route is accepted, the wildcard served" "$(route_cond wild Accepted)"
else
  poll 30 gen_count_is $((GEN_BEFORE + 1))
  check "a rule Service for the exact route only" "$(gen | jq '.items | length')" $((GEN_BEFORE + 1))
  # Its only listener on the port serves nothing of it: not accepted there.
  wild_left_out() { [[ "$(route_cond wild Accepted)" == False/*"is a wildcard, which is not served directly yet"* ]]; }
  poll 30 wild_left_out
  wild_left_out && ok "the route says its wildcard is not served directly" ||
    bad "the route says its wildcard is not served directly" "$(route_cond wild Accepted)"
  note "a.wild.example.com gets $(code a.wild.example.com /): the gateways do not list wildcard_host, so the wildcard's rule is not sent"
fi
check "the HTTP port stays with the direct routes" \
  "$(kubectl -n web get svc direct-gw-ingress-service -o json | jq -r '[.spec.ports[]?.port] | join(",")')" "$TLS_PORT"
kubectl -n web delete httproute wild wild-exact >/dev/null
poll 60 gen_count_is "$GEN_BEFORE"
check "the rule Services are as they were" "$(gen | jq '.items | length')" "$GEN_BEFORE"

echo "=== D16. two routes ask for one host and path on the HTTPS listener ==="
# Gateway API gives a host and path that two routes ask for to the older one.
# loxilb-ingress keeps one rule for a pair, whichever Ingress it came from, so
# the younger route's Ingress leaves the pair out and its status says so; once
# the older route goes, the younger one's Ingress takes it. Builds before this
# one gave both Ingresses the pair: loxilb-ingress handed it from one to the
# other, requests went to both backends, and when the one holding it went the
# other was without a rule until loxilb-ingress handled it again.
dup_route() { # <name> <backend>
  kubectl apply -f - >/dev/null <<YAML
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: $1, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: https}]
  hostnames: [dup.example.com]
  rules: [{backendRefs: [{name: $2, port: 80}]}]
YAML
}
dup_body() { curl -sk --max-time 3 --resolve "dup.example.com:$TLS_PORT:$VIP" "https://dup.example.com:$TLS_PORT/" | head -c 5; }
dup_ingresses() {
  kubectl -n web get ingress -o json |
    jq -r '[.items[] | select(any(.spec.rules[]?; .host == "dup.example.com")) | .metadata.annotations["parent-http-route"]] | sort | join(",")'
}
dup_route dup-old web-a
dup_old_served() { [[ "$(dup_body)" == web-a ]]; }
poll 60 dup_old_served || bad "dup.example.com served for the older route" "'$(dup_body)'"
# A creationTimestamp has whole seconds: the younger route is younger by one.
sleep 2
dup_route dup-new web-b
dup_new_left_out() { [[ "$(route_cond dup-new Accepted)" == False/UnsupportedValue/*'served for route web/dup-old'* ]]; }
poll 30 dup_new_left_out
dup_new_left_out && ok "the younger route says the pair is the older one's" ||
  bad "the younger route says the pair is the older one's" "$(route_cond dup-new Accepted)"
check "the older route" "$(route_cond dup-old Accepted | cut -d/ -f1-2)" "True/Accepted"
check "Ingresses for dup.example.com" "$(dup_ingresses)" "dup-old"
# Longer than loxilb-ingress's 30 seconds between handling an Ingress again.
DUP_A=0; DUP_B=0; DUP_O=0; DUP_END=$((SECONDS + 40))
while ((SECONDS < DUP_END)); do
  case "$(dup_body)" in web-a) DUP_A=$((DUP_A + 1)) ;; web-b) DUP_B=$((DUP_B + 1)) ;; *) DUP_O=$((DUP_O + 1)) ;; esac
  sleep 0.2
done
check "requests for the pair over 40 s: web-a, web-b, other" "$DUP_A,$DUP_B,$DUP_O" "$DUP_A,0,0"
kubectl -n web delete httproute dup-old >/dev/null
DUP_T0=$(date +%s.%N); DUP_MISS=0
until [[ "$(dup_body)" == web-b ]]; do
  DUP_MISS=$((DUP_MISS + 1))
  (($(echo "$(date +%s.%N) - $DUP_T0 > 45" | bc))) && break
  sleep 0.2
done
DUP_GAP=$(echo "$(date +%s.%N) - $DUP_T0" | bc | cut -c1-4)
if (($(echo "$DUP_GAP <= 10" | bc))); then
  ok "the older route gone, the younger one has the pair after ${DUP_GAP}s"
else
  bad "the older route gone, the younger one has the pair" "after ${DUP_GAP}s"
fi
note "$DUP_MISS requests went unanswered while the pair moved"
dup_new_accepted() { [[ "$(route_cond dup-new Accepted | cut -d/ -f1-2)" == True/Accepted ]]; }
poll 30 dup_new_accepted
check "the younger route" "$(route_cond dup-new Accepted | cut -d/ -f1-2)" "True/Accepted"
check "Ingresses for dup.example.com" "$(dup_ingresses)" "dup-new"
kubectl -n web delete httproute dup-new >/dev/null
dup_gone() { [[ -z "$(dup_ingresses)" ]]; }
poll 30 dup_gone
check "Ingresses for dup.example.com, the routes gone" "$(dup_ingresses)" ""

echo "=== D17. one route asks for a path twice on the HTTPS listener ==="
# loxilb-ingress makes a gateway rule of each Ingress path, and the gateway
# keeps one for a host and path, Exact and PathPrefix alike. So the route's
# Ingress has each path once: the PathPrefix /x of rule 0 rather than the Exact
# one of rule 1, as its rule serves /x as well as the paths under it; /t for
# the PathPrefix /t/ (which, sent with its slash, took /t/ alone); and for the
# rule that splits its traffic its first backend. Builds before #292 asked for
# /x twice and for / once for each backend: loxilb-ingress before its build of
# 2026-11-30 kept one of each, whichever it sent last, and finding rules
# missing made them all again every time it handled the Ingress.
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: inroute, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: https}]
  hostnames: [inr.example.com]
  rules:
    - matches: [{path: {type: PathPrefix, value: /x}}]
      backendRefs: [{name: web-b, port: 80}]
    - matches: [{path: {type: Exact, value: /x}}]
      backendRefs: [{name: web-a, port: 80}]
    - matches: [{path: {type: PathPrefix, value: /t/}}]
      backendRefs: [{name: web-b, port: 80}]
    - backendRefs: [{name: web-a, port: 80}, {name: web-b, port: 80}]
YAML
inr_body() { curl -sk --max-time 3 --resolve "inr.example.com:$TLS_PORT:$VIP" "https://inr.example.com:$TLS_PORT$1" | head -c 5; }
inr_paths() {
  kubectl -n web get ingress -o json | jq -r '[.items[] | select(.metadata.annotations["parent-http-route"] == "inroute")
    | .spec.rules[] | .http.paths[] | "\(.path)(\(.pathType))->\(.backend.service.name)"] | sort | join(",")'
}
inr_served() { [[ "$(inr_body /x/s)" == web-b && "$(inr_body /t/s)" == web-b ]]; }
poll 60 inr_served
check "the route's Ingress has each path once" "$(inr_paths)" "/(Prefix)->web-a,/t(Prefix)->web-b,/x(Prefix)->web-b"
INR=$(route_cond inroute Accepted)
[[ "$INR" == True/Accepted/* && "$INR" == *'served as a PathPrefix match of rule 0, not as an Exact match of rule 1'* &&
  "$INR" == *'rule 3 splits its traffic'* ]] &&
  ok "the route is accepted, and says what its Ingress leaves out" || bad "the route is accepted, and says what its Ingress leaves out" "$INR"
INR_SINCE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# /x is the Exact match's in Gateway API, left out for the PathPrefix, whose
# rule has it.
declare -A INR_WANT=([/x]=web-b [/x/s]=web-b [/t]=web-b [/t/s]=web-b [/]=web-a)
INR_WRONG=0; INR_N=0; INR_END=$((SECONDS + 40))
while ((SECONDS < INR_END)); do
  for p in "${!INR_WANT[@]}"; do
    INR_N=$((INR_N + 1))
    [[ "$(inr_body "$p")" == "${INR_WANT[$p]}" ]] || INR_WRONG=$((INR_WRONG + 1))
  done
  sleep 0.3
done
check "of $INR_N requests over 40 s, the ones another backend or nothing answered" "$INR_WRONG" 0
INR_ING=$(kubectl -n web get ingress -o json | jq -r '[.items[] | select(.metadata.annotations["parent-http-route"] == "inroute") | .metadata.name] | join(",")')
check "times loxilb-ingress made the Ingress's rules again meanwhile" \
  "$(kubectl -n kube-system logs -l app=loxilb-ingress --tail=-1 --since-time="$INR_SINCE" 2>/dev/null | grep 'delete+recreate' | grep -c "_${INR_ING}_")" 0
kubectl -n web delete httproute inroute >/dev/null
inr_gone() { [[ -z "$(inr_paths)" ]]; }
poll 30 inr_gone
check "the route's Ingress, the route gone" "$(inr_paths)" ""

echo "=== D18. an older route keeps a path a younger one asks for with another match ==="
# The gateway keeps one rule for a host and path, so of an Exact and a
# PathPrefix match of one path in two routes one is served: the older route's,
# whichever match it has, by direct rules on the HTTP listener and through
# loxilb-ingress on the HTTPS one alike. Builds before this one put the Exact
# match first, as Gateway API orders matches that each have their requests:
# a younger route's Exact /y took the path from an older route's PathPrefix,
# and with it /y/s, which nothing served then. Each route says in its status
# which path another has, also on the HTTP listener, where its rules are the
# Gateway's to write: there a route was not looked at again when another took
# its path or left it one, and its status stayed as it was.
xt_route() { # <name> <listener> then, for each rule, <match type> <path> <backend>
  local name=$1 listener=$2 rules=""
  shift 2
  while (($# >= 3)); do
    rules+="    - matches: [{path: {type: $1, value: $2}}]"$'\n'"      backendRefs: [{name: $3, port: 80}]"$'\n'
    shift 3
  done
  kubectl apply -f - >/dev/null <<YAML
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: $name, namespace: web}
spec:
  parentRefs: [{name: direct-gw, sectionName: $listener}]
  hostnames: [xt-$listener.example.com]
  rules:
$rules
YAML
}
xt_body() { # <listener> <path> -> the backend that answers, or the status code
  local out
  if [[ $1 == https ]]; then
    out=$(curl -sk --max-time 3 -w '\n%{http_code}' --resolve "xt-https.example.com:$TLS_PORT:$VIP" "https://xt-https.example.com:$TLS_PORT$2")
  else
    out=$(curl -s --max-time 3 -w '\n%{http_code}' -H "Host: xt-http.example.com" "http://$VIP:$PORT$2")
  fi
  case "$out" in web-a-*) echo web-a ;; web-b-*) echo web-b ;; *) tail -1 <<<"$out" ;; esac
}
xt_is() { [[ "$(xt_body "$1" "$2")" == "$3" ]]; } # <listener> <path> <answer>
xt_left_out() { [[ "$(route_cond "$1" Accepted)" == False/UnsupportedValue/*"served for route web/$2"* ]]; } # <route> <the route that has its path>
xt_whole() { local c; c=$(route_cond "$1" Accepted); [[ "$c" == True/Accepted/* && "$c" != *'served for route'* ]]; } # <route>
for L in http https; do
  # The oldest route asks for /keep only; the younger one's Exact /y is alone.
  xt_route "xt-first-$L" "$L" PathPrefix /keep web-a
  poll 60 xt_is "$L" /keep web-a
  # A creationTimestamp has whole seconds: the next route is younger by one.
  sleep 2
  xt_route "xt-exact-$L" "$L" Exact /y web-b
  poll 60 xt_is "$L" /y web-b || bad "$L: the Exact /y alone is served" "'$(xt_body "$L" /y)'"

  # The older route comes to ask for /y as a PathPrefix: it has it now.
  xt_route "xt-first-$L" "$L" PathPrefix /keep web-a PathPrefix /y web-a
  poll 60 xt_is "$L" /y web-a
  XT_A=0; XT_N=0; XT_END=$((SECONDS + 5))
  while ((SECONDS < XT_END)); do
    for p in /y /y/s; do XT_N=$((XT_N + 1)); xt_is "$L" "$p" web-a && XT_A=$((XT_A + 1)); done
    sleep 0.2
  done
  check "$L: /y and /y/s reach the older route's PathPrefix backend, of $XT_N requests over 5 s" "$XT_A" "$XT_N"
  poll 30 xt_left_out "xt-exact-$L" "xt-first-$L"
  xt_left_out "xt-exact-$L" "xt-first-$L" && ok "$L: the younger route says its path is the older one's" ||
    bad "$L: the younger route says its path is the older one's" "$(route_cond "xt-exact-$L" Accepted)"
  xt_whole "xt-first-$L" && ok "$L: the older route is accepted, with nothing left out" ||
    bad "$L: the older route is accepted, with nothing left out" "$(route_cond "xt-first-$L" Accepted)"

  # The older route goes: the Exact match has /y, and nothing has /y/s.
  kubectl -n web delete httproute "xt-first-$L" >/dev/null
  poll 60 xt_is "$L" /y web-b
  check "$L: the older route gone, /y reaches the Exact match's backend" "$(xt_body "$L" /y)" "web-b"
  check "$L: and /y/s, which the Exact match does not have, is answered" "$(xt_body "$L" /y/s)" "503"
  poll 30 xt_whole "xt-exact-$L"
  xt_whole "xt-exact-$L" && ok "$L: the route that has the path now says so" ||
    bad "$L: the route that has the path now says so" "$(route_cond "xt-exact-$L" Accepted)"

  # A younger PathPrefix does not take /y from the Exact match either, and
  # has it once that route goes.
  sleep 2
  xt_route "xt-late-$L" "$L" PathPrefix /y web-a
  poll 30 xt_left_out "xt-late-$L" "xt-exact-$L"
  xt_left_out "xt-late-$L" "xt-exact-$L" && ok "$L: a younger PathPrefix says the path is the Exact match's route's" ||
    bad "$L: a younger PathPrefix says the path is the Exact match's route's" "$(route_cond "xt-late-$L" Accepted)"
  check "$L: /y still reaches the Exact match's backend" "$(xt_body "$L" /y)" "web-b"
  kubectl -n web delete httproute "xt-exact-$L" >/dev/null
  poll 60 xt_is "$L" /y/s web-a
  check "$L: that route gone, /y and /y/s reach the PathPrefix's backend" "$(xt_body "$L" /y),$(xt_body "$L" /y/s)" "web-a,web-a"
  poll 30 xt_whole "xt-late-$L"
  xt_whole "xt-late-$L" && ok "$L: and its route says it has the path" ||
    bad "$L: and its route says it has the path" "$(route_cond "xt-late-$L" Accepted)"
  kubectl -n web delete httproute "xt-late-$L" >/dev/null
done
xt_gone() { [[ "$(xt_body http /y)" == 503 && "$(xt_body https /y)" == 503 ]]; }
poll 30 xt_gone
check "the HTTP port stays with the direct routes" "$(ingress_ports_are "$TLS_PORT" && echo yes)" "yes"

echo "=== D19. the Gateway and the routes of Run:ai ==="
# Run:ai in its Gateway API mode makes HTTPRoutes for a Gateway its user has
# made: three HTTPS listeners on one port - the cluster domain, every host
# under it for the workloads, and every host under its inference domain - with
# a certificate each in the Gateway's namespace, and routes without a
# sectionName in other namespaces (fixtures/runai.yaml). All of it goes
# through loxilb-ingress. What the gateways under it do not do yet is noted:
# they set no response header and rewrite no path.
RAI=rai.example.com
RAI_PORT=443
rai_backend() { # <namespace> <name> <service port> - an echo backend (fixtures/echo-serve.sh)
  kubectl create namespace "$1" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$1" create configmap echo --from-file=serve.sh="$HERE/fixtures/echo-serve.sh" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: $2, namespace: $1}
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
      volumes: [{name: scripts, configMap: {name: echo}}]
---
apiVersion: v1
kind: Service
metadata: {name: $2, namespace: $1}
spec:
  selector: {app: $2}
  ports: [{port: $3, targetPort: 8000}]
YAML
}
rai_cert() { # <secret> <host> - a certificate for host in the Gateway's namespace
  local dir
  dir=$(mktemp -d)
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=$2" -addext "subjectAltName=DNS:$2" \
    -keyout "$dir/key" -out "$dir/crt" >/dev/null 2>&1
  kubectl -n runai create secret tls "$1" --cert="$dir/crt" --key="$dir/key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  rm -rf "$dir"
}
# Service ports differ from the pods' 8000, as Kourier's 80 does from 8080.
rai_backend runai cluster-api 4190
rai_backend runai-backend traefik 8080
rai_backend knative-serving kourier 80
rai_backend runai-proj1 wl 8888
rai_backend runai-proj1 nim 9000
rai_cert runai-cluster-domain-tls-secret "$RAI"
rai_cert runai-cluster-domain-star-tls-secret "*.$RAI"
rai_cert runai-cluster-inference-tls-secret "*.runai-inference.$RAI"
kubectl apply -f "$HERE/fixtures/runai.yaml" >/dev/null

rai() { # <host> <path> [curl arguments] - the answer of the backend it reaches
  local host=$1 path=$2
  shift 2
  curl -sk --max-time 10 --resolve "$host:$RAI_PORT:$VIP" "$@" "https://$host:$RAI_PORT$path"
}
rai_code() { rai "$1" "$2" -o /dev/null -w '%{http_code}'; }
rai_svc() { rai "$@" | sed -n 's/^svc=//p'; }
rai_cond() { # <namespace> <route> <type> -> status/reason/message of this controller's condition
  kubectl -n "$1" get httproute "$2" -o json |
    jq -r --arg t "$3" '.status.parents[]? | select(.controllerName=="loxilb.io/loxilb")
                        | .conditions[]? | select(.type==$t) | "\(.status)/\(.reason)/\(.message)"' | head -1
}
rai_served() {
  [[ "$(rai_svc "$RAI" /)" == traefik && "$(rai_svc "$RAI" /cluster-api/v1)" == cluster-api &&
    "$(rai_svc "proj1-wl.$RAI" /)" == wl && "$(rai_svc "$RAI" /proj1/nim/v1)" == nim &&
    "$(rai_svc "svc1-ns1.runai-inference.$RAI" /)" == kourier ]]
}
poll 120 rai_served || bad "Run:ai's routes are served" "$(rai_svc "$RAI" /),$(rai_svc "proj1-wl.$RAI" /),$(rai_svc "svc1-ns1.runai-inference.$RAI" /)"

# Run:ai's installer waits for the Gateway, and its operator for the cluster
# API's route.
RAI_GW=$(kubectl -n runai get gateway runai-gw -o json)
check "the Gateway is accepted and programmed" \
  "$(jq -r '[.status.conditions[] | select(.type=="Accepted" or .type=="Programmed") | "\(.type)=\(.status)"] | sort | join(",")' <<<"$RAI_GW")" \
  "Accepted=True,Programmed=True"
check "its three listeners on one port are programmed" \
  "$(jq -r '[.status.listeners[] | "\(.name)=" + (.conditions[] | select(.type=="Programmed") | .status)] | sort | join(",")' <<<"$RAI_GW")" \
  "https-cluster-domain=True,https-inference=True,https-workloads=True"
RAI_ROUTES="runai/cluster-api-httproute runai-backend/runai-backend knative-serving/knative-serving runai-proj1/wl-host runai-proj1/wl-path runai-proj1/nim"
RAI_NOT=""
for r in $RAI_ROUTES; do
  [[ "$(rai_cond "${r%/*}" "${r#*/}" Accepted | cut -d/ -f1-2)" == True/Accepted &&
    "$(rai_cond "${r%/*}" "${r#*/}" ResolvedRefs | cut -d/ -f1)" == True ]] || RAI_NOT+="$r "
done
check "routes without a sectionName, not accepted or not resolved" "$RAI_NOT" ""
# The routes are served without their filters, and say so.
RAI_API=$(rai_cond runai cluster-api-httproute Accepted)
RAI_NIM=$(rai_cond runai-proj1 nim Accepted)
[[ "$RAI_API" == True/Accepted/*'has filters (ResponseHeaderModifier)'*'not applied'* &&
  "$RAI_NIM" == True/Accepted/*'has filters (URLRewrite)'*'not applied'* ]] &&
  ok "the routes with filters say they are not applied" ||
  bad "the routes with filters say they are not applied" "$RAI_API; $RAI_NIM"
# The certificates are the Gateway's, so the Ingresses are with it, each with
# its listener's Secret; Knative's host is under both wildcard listeners and
# is the more specific one's.
check "each route's Ingress is in the Gateway's namespace, with its listener's Secret" \
  "$(kubectl get ingress -A -o json | jq -r '[.items[] | select(.metadata.annotations["parent-gateway"] == "runai-gw")
     | "\(.metadata.namespace)/\(.metadata.annotations["parent-http-route"])=\(.metadata.annotations["parent-listener"]):\([.spec.tls[]?.secretName] | join("+"))"] | sort | join(" ")')" \
  "runai/cluster-api-httproute=https-cluster-domain:runai-cluster-domain-tls-secret runai/knative-serving=https-inference:runai-cluster-inference-tls-secret runai/nim=https-cluster-domain:runai-cluster-domain-tls-secret runai/runai-backend=https-cluster-domain:runai-cluster-domain-tls-secret runai/wl-host=https-workloads:runai-cluster-domain-star-tls-secret runai/wl-path=https-cluster-domain:runai-cluster-domain-tls-secret"

check "the cluster domain: /, /cluster-api, a workload's path, a NIM's path" \
  "$(rai_svc "$RAI" /),$(rai_svc "$RAI" /cluster-api/v1/x),$(rai_svc "$RAI" /proj1/wl2/tree),$(rai_svc "$RAI" /proj1/nim/v1/models)" \
  "traefik,cluster-api,wl,nim"
check "a workload's host" "$(rai_svc "proj1-wl.$RAI" /lab)" "wl"
check "an inference host reaches Kourier, by the route's wildcard hostname" "$(rai_svc "svc1-ns1.runai-inference.$RAI" /v1/chat)" "kourier"
check "a host under the cluster domain no route names" "$(rai_code "nobody.$RAI" /)" "503"
rai_fp() { openssl x509 -noout -fingerprint -sha256 2>/dev/null; }
rai_offered() { echo | timeout 5 openssl s_client -connect "$VIP:$RAI_PORT" -servername "$1" 2>/dev/null | rai_fp; } # <host>
rai_secret() { kubectl -n runai get secret "$1" -o jsonpath='{.data.tls\.crt}' | base64 -d | rai_fp; }      # <secret>
RAI_CERTS=""
for hs in "$RAI=runai-cluster-domain-tls-secret" "proj1-wl.$RAI=runai-cluster-domain-star-tls-secret" \
  "svc1-ns1.runai-inference.$RAI=runai-cluster-inference-tls-secret"; do
  [[ -n "$(rai_offered "${hs%%=*}")" && "$(rai_offered "${hs%%=*}")" == "$(rai_secret "${hs#*=}")" ]] || RAI_CERTS+="${hs%%=*} "
done
check "hosts offered another certificate than their listener's" "$RAI_CERTS" ""
# The cluster API's exec and attach, and a notebook's kernels, are WebSockets.
rai_upgrade() { # <host> <path> -> the status line and who answered
  rai "$1" "$2" --http1.1 -i -N --max-time 3 -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
    -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' 2>/dev/null |
    tr -d '\r' | awk 'NR==1 {printf "%s", $2} tolower($1)=="x-served-by:" {printf " %s", $2}'
}
check "an upgrade request to the cluster API" "$(rai_upgrade "$RAI" /cluster-api/exec)" "101 cluster-api"
check "an upgrade request to a workload's host" "$(rai_upgrade "proj1-wl.$RAI" /api/kernels/1/channels)" "101 wl"
check "the backend is told the request came over https, for which host" \
  "$(rai "proj1-wl.$RAI" / | grep -i -E '^x-forwarded-(proto|host):' | tr -d ' ' | tr 'A-Z' 'a-z' | sort | tr '\n' ' ')" \
  "x-forwarded-host:proj1-wl.$RAI x-forwarded-proto:https "
RAI_UP=$(mktemp)
head -c 16777216 /dev/zero > "$RAI_UP"
check "a 16 MiB upload with Content-Length reaches the backend whole" \
  "$(rai "proj1-wl.$RAI" /upload -X POST -H 'Expect:' -H 'Content-Type: application/octet-stream' --data-binary @"$RAI_UP" | sed -n 's/^body-bytes=//p')" "16777216"
RAI_CHUNKED=$(rai "proj1-wl.$RAI" /upload -o /dev/null -w '%{http_code}' -X POST -H 'Expect:' -H 'Transfer-Encoding: chunked' \
  -H 'Content-Type: application/octet-stream' --data-binary @"$RAI_UP")
rm -f "$RAI_UP"
[[ "$RAI_CHUNKED" == 200 ]] && ok "a 16 MiB chunked upload is answered" ||
  note "a 16 MiB chunked upload gets $RAI_CHUNKED: a gateway up to v0.9.9.2, which loxilb-ingress is built on before 2026-12-08, holds a chunked body in 1 MiB"
if rai "$RAI" / -D - -o /dev/null | grep -qi '^x-frame-options:'; then
  ok "the response headers the control plane's route sets are there"
else
  note "the response headers the control plane's route sets are not there: the gateway sets none"
fi
RAI_PATH=$(rai "$RAI" /proj1/nim/v1/models | sed -n 's/^request=[A-Z]* \([^ ]*\).*/\1/p')
[[ "$RAI_PATH" == /v1/models ]] && ok "the NIM's backend gets its path without the prefix" ||
  note "the NIM's backend gets $RAI_PATH, not /v1/models: the gateway rewrites no path"

# X-Forwarded-For. loxilb-ingress writes it, with X-Forwarded-Proto and
# X-Forwarded-Host, in place of what the client sent, on an Ingress annotated
# loxilb.io/forwarded-for: "true" (loxilb-io/loxilb-ingress#40). kube-loxilb
# writes that for a Gateway annotated so while every loxilb-ingress pod lists
# forwarded-for in its loxilb.io/ingress-features annotation, as the
# manifest's pod template does, and a route's own annotation comes before its
# Gateway's. The address is the one loxilb-ingress sees the connection from,
# which behind a gateway in onearm is not the client's.
RAI_SENT=192.0.2.99
rai_xff() { # <host> <path> [curl arguments] -> each X-Forwarded-For the backend got of a request that brought one
  rai "$1" "$2" -H "X-Forwarded-For: $RAI_SENT" "${@:3}" | tr -d '\r' | grep -i '^x-forwarded-for:' | sed 's/^[^:]*: *//' | paste -sd'|'
}
rai_xff_is() { [[ "$(rai_xff "$1" "$2")" == "$3" ]]; } # <host> <path> <value>
rai_xff_written() { # <host> <path> - one address, and not the client's
  local got
  got=$(rai_xff "$1" "$2")
  [[ "$got" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ && "$got" != "$RAI_SENT" ]]
}
rai_ff() { # -> the loxilb.io/forwarded-for of the Gateway's Ingresses, "-" for one without
  kubectl get ingress -A -o json | jq -r '[.items[] | select(.metadata.annotations["parent-gateway"] == "runai-gw")
    | .metadata.annotations["loxilb.io/forwarded-for"] // "-"] | unique | join(",")'
}
rai_ff_is() { [[ "$(rai_ff)" == "$1" ]]; }
rai_pods() { kubectl -n kube-system get pods -l app=loxilb-ingress -o json | jq -c '[.items[] | select(.metadata.deletionTimestamp == null)]'; }
rai_reads_ff() { # every loxilb-ingress pod lists forwarded-for
  rai_pods | jq -e 'length > 0 and all(.[]; (.metadata.annotations["loxilb.io/ingress-features"] // "")
                    | split(",") | map(gsub("^ +| +$"; "")) | any(. == "forwarded-for"))' >/dev/null
}
rai_unapplied() { rai_cond runai-proj1 wl-host Accepted | grep -o "the Gateway's loxilb.io/forwarded-for is not applied.*"; }
rai_quiet() { [[ -z "$(rai_unapplied)" ]]; }
rai_probe() { # <file> <host> <path> - "<time> <who answered>" a request, until $PROBE.stop is there
  while [[ ! -e "$PROBE.stop" ]]; do
    printf '%s %s\n' "$(date +%s.%N | cut -c1-14)" "$(rai_svc "$2" "$3" --max-time 2)"
    sleep 0.05
  done >"$1"
}
check "with nothing asking for it, the backend gets the X-Forwarded-For the client sent" "$(rai_xff "proj1-wl.$RAI" /)" "$RAI_SENT"
kubectl -n runai annotate gateway runai-gw loxilb.io/forwarded-for=true --overwrite >/dev/null
if rai_reads_ff; then
  poll 60 rai_ff_is true
  check "the Gateway asks for X-Forwarded-For: each of its Ingresses is annotated" "$(rai_ff)" "true"
  poll 60 rai_xff_written "proj1-wl.$RAI" /
  RAI_FROM=$(rai_xff "proj1-wl.$RAI" /)
  if rai_xff_written "proj1-wl.$RAI" /; then
    ok "the backend gets one X-Forwarded-For, an address, without what the client sent"
  else
    bad "the backend gets one X-Forwarded-For, an address, without what the client sent" "$RAI_FROM"
  fi
  note "X-Forwarded-For is $RAI_FROM, where loxilb-ingress sees the connection from, not the client's $NET_GATEWAY"
  check "and X-Forwarded-Proto and X-Forwarded-Host in place of the client's" \
    "$(rai "proj1-wl.$RAI" / -H 'X-Forwarded-Proto: gopher' -H 'X-Forwarded-Host: other.example' | tr -d '\r' |
      grep -i -E '^x-forwarded-(proto|host):' | tr -d ' ' | tr 'A-Z' 'a-z' | sort | tr '\n' ' ')" \
    "x-forwarded-host:proj1-wl.$RAI x-forwarded-proto:https "
  RAI_NOT=""
  for hp in "$RAI=/" "$RAI=/cluster-api/v1" "$RAI=/proj1/wl2/tree" "$RAI=/proj1/nim/v1" "svc1-ns1.runai-inference.$RAI=/"; do
    poll 30 rai_xff_is "${hp%%=*}" "${hp#*=}" "$RAI_FROM" || RAI_NOT+="${hp%%=*}${hp#*=} "
  done
  check "the Gateway's other routes whose backends do not get it" "$RAI_NOT" ""
  check "no route says it is not applied" "$(rai_unapplied)" ""

  # A route's own annotation comes first: one that says false is left out, on
  # the port and the host its Gateway's other routes are served on.
  kubectl -n runai-backend annotate httproute runai-backend loxilb.io/forwarded-for=false --overwrite >/dev/null
  poll 60 rai_xff_is "$RAI" / "$RAI_SENT"
  check "a route annotated false: its backend gets what the client sent" "$(rai_xff "$RAI" /)" "$RAI_SENT"
  check "the routes beside it, on its host and on another, get loxilb-ingress's still" \
    "$(rai_xff "$RAI" /cluster-api/v1),$(rai_xff "proj1-wl.$RAI" /)" "$RAI_FROM,$RAI_FROM"

  # loxilb-ingress takes an Ingress's rules out and puts them in again when
  # the annotation changes, and a request to that route can go unanswered
  # meanwhile. The route beside it, on the same host, keeps its rules.
  PROBE="$WORK/d19-requests"
  rm -f "$PROBE".*
  rai_probe "$PROBE.changed" "$RAI" / &
  RAI_P1=$!
  rai_probe "$PROBE.beside" "$RAI" /cluster-api/v1 &
  RAI_P2=$!
  sleep 2
  kubectl -n runai-backend annotate httproute runai-backend loxilb.io/forwarded-for- >/dev/null
  poll 60 rai_xff_is "$RAI" / "$RAI_FROM"
  check "the annotation gone from the route, its Gateway's holds for it again" "$(rai_xff "$RAI" /)" "$RAI_FROM"
  for v in false true false; do
    sleep 1
    kubectl -n runai-backend annotate httproute runai-backend loxilb.io/forwarded-for=$v --overwrite >/dev/null
    [[ $v == true ]] && poll 60 rai_xff_is "$RAI" / "$RAI_FROM" || poll 60 rai_xff_is "$RAI" / "$RAI_SENT"
  done
  sleep 1
  kubectl -n runai-backend annotate httproute runai-backend loxilb.io/forwarded-for- >/dev/null
  poll 60 rai_xff_is "$RAI" / "$RAI_FROM"
  sleep 2
  touch "$PROBE.stop"
  wait "$RAI_P1" "$RAI_P2"
  if [[ $(wc -l <"$PROBE.beside") -lt 20 ]]; then
    bad "requests to the route beside it while a route's annotation changed" "only $(wc -l <"$PROBE.beside") sent"
  else
    check "requests to the route beside it that went unanswered while a route's annotation changed five times" \
      "$(awk '$2 != "cluster-api"' "$PROBE.beside" | wc -l)" 0
  fi
  note "$(awk '$2 != "traefik"' "$PROBE.changed" | wc -l) of $(wc -l <"$PROBE.changed") requests to the route went unanswered while its loxilb.io/forwarded-for changed five times: loxilb-ingress takes the Ingress's rules out and puts them in again"

  # loxilb-ingress restarts. With its one pod on its way out there is, for a
  # while, no pod to list the feature: the annotation stays on the Ingresses,
  # and no request is answered with the X-Forwarded-For the client sent,
  # neither by the pod that goes nor by the one that comes.
  rm -f "$PROBE".*
  (while [[ ! -e "$PROBE.stop" ]]; do
    printf '%s %s\n' "$(date +%s.%N | cut -c1-14)" "$(rai_xff "proj1-wl.$RAI" / --max-time 2)"
    sleep 0.05
  done >"$PROBE.xff") &
  RAI_P1=$!
  (while [[ ! -e "$PROBE.stop" ]]; do
    printf '%s %s\n' "$(date +%s.%N | cut -c1-14)" "$(rai_ff)"
    sleep 0.2
  done >"$PROBE.ff") &
  RAI_P2=$!
  sleep 2
  kubectl -n kube-system rollout restart ds/loxilb-ingress >/dev/null
  kubectl -n kube-system rollout status ds/loxilb-ingress --timeout=180s >/dev/null ||
    bad "loxilb-ingress restarted" "rollout did not finish"
  poll 60 rai_served
  poll 60 rai_xff_is "proj1-wl.$RAI" / "$RAI_FROM"
  sleep 3
  touch "$PROBE.stop"
  wait "$RAI_P1" "$RAI_P2"
  check "the Ingresses keep the annotation while loxilb-ingress restarts" "$(awk '{print $2}' "$PROBE.ff" | sort -u | paste -sd' ')" "true"
  if [[ $(awk -v w="$RAI_FROM" '$2 == w' "$PROBE.xff" | wc -l) -lt 20 ]]; then
    bad "requests answered while loxilb-ingress restarted" "only $(awk -v w="$RAI_FROM" '$2 == w' "$PROBE.xff" | wc -l) of $(wc -l <"$PROBE.xff") with loxilb-ingress's X-Forwarded-For"
  else
    check "requests answered with the client's X-Forwarded-For while loxilb-ingress restarted" \
      "$(awk -v s="$RAI_SENT" 'index($0, s)' "$PROBE.xff" | wc -l)" 0
  fi

  # A pod that stops listing it, as one running an image without it would not
  # list it: it goes from the Ingresses, and the routes say why.
  RAI_POD=$(rai_pods | jq -r '.[0].metadata.name')
  kubectl -n kube-system annotate pod "$RAI_POD" loxilb.io/ingress-features- >/dev/null
  poll 60 rai_ff_is -
  check "a loxilb-ingress pod stops listing it: it is off the Gateway's Ingresses" "$(rai_ff)" "-"
  poll 30 rai_unapplied
  check "and the route says so, naming the pod" "$(rai_unapplied)" \
    "the Gateway's loxilb.io/forwarded-for is not applied: loxilb-ingress pod kube-system/$RAI_POD does not list forwarded-for in the loxilb.io/ingress-features annotation"
  poll 60 rai_xff_is "proj1-wl.$RAI" / "$RAI_SENT"
  check "and the backend gets what the client sent" "$(rai_xff "proj1-wl.$RAI" /)" "$RAI_SENT"
  kubectl -n kube-system annotate pod "$RAI_POD" loxilb.io/ingress-features=forwarded-for >/dev/null
  poll 60 rai_ff_is true
  check "the pod lists it again: it is back on the Ingresses" "$(rai_ff)" "true"
  poll 60 rai_xff_is "proj1-wl.$RAI" / "$RAI_FROM"
  poll 30 rai_quiet
  check "and the backend gets loxilb-ingress's, the route saying nothing of it" "$(rai_xff "proj1-wl.$RAI" /)$(rai_unapplied)" "$RAI_FROM"
else
  # An image that does not read the annotation (LOXILB_INGRESS_FEATURES=).
  poll 30 rai_unapplied
  check "no loxilb-ingress pod lists forwarded-for: the Gateway's Ingresses are without it" "$(rai_ff)" "-"
  RAI_WHY=$(rai_unapplied)
  [[ "$RAI_WHY" == *"not list forwarded-for in the loxilb.io/ingress-features annotation" ]] &&
    ok "and the route says it is not applied, and which pod does not list it" ||
    bad "and the route says it is not applied, and which pod does not list it" "$RAI_WHY"
  note "the backend gets no X-Forwarded-For of loxilb-ingress's: its pods do not list forwarded-for"
fi
kubectl -n runai annotate gateway runai-gw loxilb.io/forwarded-for- >/dev/null
poll 60 rai_ff_is -
check "the annotation gone from the Gateway, it is off its Ingresses" "$(rai_ff)" "-"
poll 60 rai_xff_is "proj1-wl.$RAI" / "$RAI_SENT"
poll 30 rai_quiet
check "and the backend gets what the client sent, the route saying nothing of it" "$(rai_xff "proj1-wl.$RAI" /)$(rai_unapplied)" "$RAI_SENT"
poll 60 rai_served

# A pool on the inference listener (fixtures/runai-pool.yaml). A pool's rule
# terminates no TLS, so it is not served on an HTTPS listener: the pool and
# its route say so, and the port stays with the ingress service, with every
# host on it. Such a route used to take the port, and the ingress service
# went with it.
kubectl apply -f "$HERE/fixtures/runai-pool.yaml" >/dev/null
rai_pool_cond() { # -> status/reason/message of the pool's Accepted condition under the Gateway
  kubectl -n runai-proj1 get inferencepool nim-pool -o json |
    jq -r '.status.parents[]? | select(.parentRef.name=="runai-gw") | .conditions[]?
           | select(.type=="Accepted") | "\(.status)/\(.reason)/\(.message)"' | head -1
}
rai_pool_refused() { [[ "$(rai_cond runai-proj1 nim-pool Accepted)" == False/* && "$(rai_pool_cond)" == False/* ]]; }
poll 60 rai_pool_refused
RAI_POOL_ROUTE=$(rai_cond runai-proj1 nim-pool Accepted)
[[ "$RAI_POOL_ROUTE" == False/UnsupportedValue/*'listener https-inference does not serve the route: it is HTTPS'* ]] &&
  ok "a pool's route on an HTTPS listener is not accepted, and says why" ||
  bad "a pool's route on an HTTPS listener is not accepted, and says why" "$RAI_POOL_ROUTE"
RAI_POOL=$(rai_pool_cond)
[[ "$RAI_POOL" == False/HTTPRouteNotAccepted/*'listener https-inference is HTTPS'* ]] &&
  ok "the pool is not accepted under the Gateway, and names the listener" ||
  bad "the pool is not accepted under the Gateway, and names the listener" "$RAI_POOL"
check "no Service is made for the pool" "$(kubectl -n runai-proj1 get svc -l loxilb.io/inference-pool=nim-pool -o name)" ""
check "the ingress service keeps the port" \
  "$(kubectl -n runai get svc runai-gw-ingress-service -o jsonpath='{.spec.ports[*].port}')" "$RAI_PORT"
check "every host on the port answers as before" "$(rai_served && echo yes)" "yes"
kubectl delete -f "$HERE/fixtures/runai-pool.yaml" --wait=false >/dev/null 2>&1

kubectl delete -f "$HERE/fixtures/runai.yaml" --wait=false >/dev/null 2>&1
rai_gone() { [[ -z "$(kubectl get ingress -A -o json | jq -r '.items[] | select(.metadata.annotations["parent-gateway"] == "runai-gw") | .metadata.name')" ]]; }
poll 60 rai_gone
check "the routes and the Gateway gone, their Ingresses" \
  "$(kubectl get ingress -A -o json | jq -r '[.items[] | select(.metadata.annotations["parent-gateway"] == "runai-gw") | .metadata.name] | join(",")')" ""
kubectl delete namespace runai runai-backend knative-serving runai-proj1 --wait=false >/dev/null 2>&1
poll 30 served_by shop.example.com /api/x web-a
check "direct-gw's routes are served as before" "$(served_by shop.example.com /api/x web-a && tls_served && echo yes)" "yes"

echo "=== D19b. a Gateway with direct routes asks for X-Forwarded-For ==="
# The rules kube-loxilb sends the gateways for an HTTP listener's routes are
# sent without it, and those routes say so. The HTTPS listener's route is
# loxilb-ingress's, and its Ingress is annotated as any Gateway's is.
direct_unapplied() { route_cond shop-api Accepted | grep -o "the Gateway's loxilb.io/forwarded-for is not applied.*"; }
direct_quiet() { [[ -z "$(direct_unapplied)" ]]; }
direct_ff() { # -> the loxilb.io/forwarded-for of direct-gw's Ingresses and of its ingress service, "-" for one without
  kubectl get ingress -A -o json | jq -r '[.items[] | select(.metadata.annotations["parent-gateway"] == "direct-gw")
    | .metadata.annotations["loxilb.io/forwarded-for"] // "-"] | unique | join(",")' | tr '\n' ' '
  kubectl -n web get svc direct-gw-ingress-service -o json | jq -r '.metadata.annotations["loxilb.io/forwarded-for"] // "-"'
}
direct_ff_is() { [[ "$(direct_ff)" == "$1" ]]; }
kubectl -n web annotate gateway direct-gw loxilb.io/forwarded-for=true --overwrite >/dev/null
poll 30 direct_unapplied
DIRECT_WHY=$(direct_unapplied)
[[ "$DIRECT_WHY" == "the Gateway's loxilb.io/forwarded-for is not applied: the listener is served by direct rules, which are sent without it"* ]] &&
  ok "a route served by direct rules says X-Forwarded-For is not applied to it" ||
  bad "a route served by direct rules says X-Forwarded-For is not applied to it" "$(route_cond shop-api Accepted)"
if rai_reads_ff; then
  poll 30 direct_ff_is "true true"
  check "the HTTPS listener's Ingress is annotated" "$(direct_ff | cut -d' ' -f1)" "true"
else
  note "no loxilb-ingress pod lists forwarded-for: the HTTPS listener's Ingress is not annotated"
fi
poll 30 tls_served
check "both listeners are served as before" "$(served_by shop.example.com /api/x web-a && tls_served && echo yes)" "yes"
kubectl -n web annotate gateway direct-gw loxilb.io/forwarded-for- >/dev/null
poll 30 direct_quiet
poll 30 direct_ff_is "- -"
check "the annotation gone from the Gateway: the route says nothing of it, and the Ingress is without it" \
  "$(direct_unapplied)$(direct_ff)" "- -"
poll 30 tls_served

echo "=== D20. the ingress service keeps its Gateway's annotations and traffic policy ==="
# direct-gw's HTTPS listener goes through loxilb-ingress, behind an L4 rule of
# its ingress service on each gateway. That rule is made from the Service's
# loxilb.io/ annotations and its externalTrafficPolicy, and both are the
# Gateway's to say, after the Service is made as well: its annotations are
# the Service's, and loxilb.io/external-traffic-policy names the policy. What
# is changed on the Service by hand is put back, and the Service says why: its
# labels name the Gateway and kube-loxilb, and an event on it says what was
# set from the Gateway.
ING_SVC=direct-gw-ingress-service
POLICY=loxilb.io/external-traffic-policy
l4_rule() { # <gateway addr> -> the timeout and the number of endpoints of the HTTPS port's L4 rule
  rules "$1" | jq -r --arg ip "$VIP" --argjson p "$TLS_PORT" \
    '[.lbAttr[]? | select(.serviceArguments.externalIP==$ip and .serviceArguments.port==$p)
      | "timeout=\(.serviceArguments.inactiveTimeOut) endpoints=\(.endpoints | length)"] | join(" ")'
}
l4_rules_are() { [[ "$(l4_rule "$IGW1_ADDR")" == "$1" && "$(l4_rule "$IGW2_ADDR")" == "$1" ]]; }
svc_settings() { # the Service's loxilb.io/ annotations, without the prefix
  kubectl -n web get svc "$ING_SVC" -o json | jq -r '[.metadata.annotations | to_entries[]
    | select(.key | startswith("loxilb.io/")) | "\(.key | ltrimstr("loxilb.io/"))=\(.value)"] | sort | join(" ")'
}
svc_settings_are() { [[ "$(svc_settings)" == "$1" ]]; }
svc_policy() { kubectl -n web get svc "$ING_SVC" -o jsonpath='{.spec.externalTrafficPolicy}'; }
svc_policy_is() { [[ "$(svc_policy)" == "$1" ]]; }
policy_event() {
  kubectl -n web get events --field-selector involvedObject.kind=Gateway,involvedObject.name=direct-gw -o json |
    jq -e '.items[] | select(.reason=="InvalidExternalTrafficPolicy")'
}
svc_label() { kubectl -n web get svc "$ING_SVC" -o json | jq -r --arg k "$1" '.metadata.labels[$k] // ""'; }
svc_label_is() { [[ "$(svc_label "$1")" == "$2" ]]; }
svc_said() { # <start of a message> -> how many times the Service's events of being set from its Gateway said it
  kubectl -n web get events --field-selector "involvedObject.kind=Service,involvedObject.name=$ING_SVC,reason=SetFromGateway" -o json |
    jq -r --arg m "$1" '[.items[] | select(.message | startswith($m)) | (.count // 1)] | add // 0'
}
svc_said_more() { (( $(svc_said "$1") > $2 )); } # <start of a message> <times before>

poll 30 l4_rules_are "timeout=1800 endpoints=1"
check "the L4 rule of the HTTPS port, on each gateway" "$(l4_rule "$IGW1_ADDR") / $(l4_rule "$IGW2_ADDR")" "timeout=1800 endpoints=1 / timeout=1800 endpoints=1"
check "the Service has the Gateway's one setting and Cluster" "$(svc_settings) $(svc_policy)" "lbmode=onearm Cluster"
check "its labels name the Gateway and kube-loxilb" \
  "$(svc_label gateway.networking.k8s.io/gateway-name) $(svc_label app.kubernetes.io/managed-by)" "direct-gw kube-loxilb"

kubectl -n web annotate gateway direct-gw loxilb.io/timeout=300 --overwrite >/dev/null
poll 30 l4_rules_are "timeout=300 endpoints=1"
check "an annotation the Gateway takes later is on its Service" "$(svc_settings)" "lbmode=onearm timeout=300"
check "and in the rule on each gateway" "$(l4_rule "$IGW1_ADDR") / $(l4_rule "$IGW2_ADDR")" "timeout=300 endpoints=1 / timeout=300 endpoints=1"
poll 20 tls_served
check "the HTTPS listener is served with it" "$(tls_served && echo yes)" "yes"

kubectl -n web annotate gateway direct-gw loxilb.io/timeout- >/dev/null
poll 30 l4_rules_are "timeout=1800 endpoints=1"
check "one the Gateway drops is off its Service" "$(svc_settings)" "lbmode=onearm"
check "and out of the rule on each gateway" "$(l4_rule "$IGW1_ADDR") / $(l4_rule "$IGW2_ADDR")" "timeout=1800 endpoints=1 / timeout=1800 endpoints=1"

# The Gateway dropping it was said in the same words: one more of them.
WENT="annotation loxilb.io/timeout removed: Gateway web/direct-gw sets this Service's"
SAID="$(svc_said "$WENT")"
kubectl -n web annotate svc "$ING_SVC" loxilb.io/timeout=77 example.net/note=kept --overwrite >/dev/null
poll 20 svc_settings_are "lbmode=onearm"
poll 30 l4_rules_are "timeout=1800 endpoints=1"
check "a loxilb.io/ annotation put on the Service by hand goes" "$(svc_settings)" "lbmode=onearm"
check "and another one there stays" "$(kubectl -n web get svc "$ING_SVC" -o jsonpath='{.metadata.annotations.example\.net/note}')" "kept"
check "the rule is the Gateway's again" "$(l4_rule "$IGW1_ADDR") / $(l4_rule "$IGW2_ADDR")" "timeout=1800 endpoints=1 / timeout=1800 endpoints=1"
poll 20 svc_said_more "$WENT" "$SAID"
check "an event on the Service says what went and which Gateway sets it" "$(svc_said_more "$WENT" "$SAID" && echo yes)" "yes"
kubectl -n web annotate svc "$ING_SVC" example.net/note- >/dev/null

kubectl -n web label svc "$ING_SVC" app.kubernetes.io/managed-by- >/dev/null
poll 20 svc_label_is app.kubernetes.io/managed-by kube-loxilb
check "a label of the two taken off by hand is back" "$(svc_label app.kubernetes.io/managed-by)" "kube-loxilb"

kubectl -n web annotate gateway direct-gw "$POLICY=Local" --overwrite >/dev/null
poll 20 svc_policy_is Local
check "the Service takes the policy its Gateway asks for" "$(svc_policy)" "Local"
check "its health check node port is there" "$(kubectl -n web get svc "$ING_SVC" -o json | jq -r '(.spec.healthCheckNodePort // 0) > 0')" "true"
# The rule goes to the nodes that hold a loxilb-ingress pod, by the Service's
# EndpointSlice: the one node here. For 10 s every request is answered.
poll 20 tls_served
POLICY_BAD=0
for _ in $(seq 1 20); do
  tls_served || POLICY_BAD=$((POLICY_BAD+1))
  sleep 0.5
done
check "with Local the HTTPS listener is served, 20 requests over 10 s" "$POLICY_BAD" "0"
check "its rule keeps the node of loxilb-ingress" "$(l4_rule "$IGW1_ADDR") / $(l4_rule "$IGW2_ADDR")" "timeout=1800 endpoints=1 / timeout=1800 endpoints=1"

kubectl -n web annotate gateway direct-gw "$POLICY=node" --overwrite >/dev/null
poll 20 svc_policy_is Cluster
check "a value that is no policy leaves Cluster" "$(svc_policy)" "Cluster"
poll 20 policy_event
check "and is said in an event on the Gateway" "$(policy_event >/dev/null 2>&1 && echo yes)" "yes"

kubectl -n web annotate gateway direct-gw "$POLICY-" >/dev/null
kubectl -n web patch svc "$ING_SVC" --type=merge -p '{"spec":{"externalTrafficPolicy":"Local"}}' >/dev/null
sleep 2
poll 20 svc_policy_is Cluster
check "a policy set on the Service by hand goes" "$(svc_policy)" "Cluster"
check "with its health check node port" "$(kubectl -n web get svc "$ING_SVC" -o json | jq -r '.spec.healthCheckNodePort // 0')" "0"
# Nothing but the policy was set then, which no earlier event starts with.
poll 20 svc_said_more "externalTrafficPolicy set to Cluster: Gateway web/direct-gw sets this Service's" 0
check "and an event on the Service says so" \
  "$(svc_said_more "externalTrafficPolicy set to Cluster: Gateway web/direct-gw sets this Service's" 0 && echo yes)" "yes"
poll 20 tls_served
check "direct-gw's routes are served as before" "$(served_by shop.example.com /api/x web-a && tls_served && echo yes)" "yes"
check "the HTTP port stays with the direct routes" "$(ingress_ports_are "$TLS_PORT" && echo yes)" "yes"

echo
echo "=== D21. a route with a client certificate setting the HTTPS port does not have ==="
# loxilb-ingress puts the HTTPS paths of every Ingress on its one port 443,
# which asks for a client certificate as the oldest of them sets it. A route
# that sets it otherwise (loxilb.io/mtls-frontend-*) has the HTTPS paths of
# its Ingress left out. Each pod notes that on the Ingress, under
# loxilb.io/client-cert-conflict.<pod> (loxilb-ingress #38), and the route's
# status passes it on, naming the route the port follows. The route stays
# accepted, and is served once it asks for what the port has.
kubectl -n web get secret web-cert -o jsonpath='{.data.tls\.crt}' | base64 -d >"$WORK/d21-ca.crt"
kubectl -n web create secret generic d21-client-ca --from-file=client-ca.crt="$WORK/d21-ca.crt" --dry-run=client -o yaml |
  kubectl apply -f - >/dev/null
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: needs-cert
  namespace: web
  annotations:
    loxilb.io/mtls-frontend-mode: required
    loxilb.io/mtls-frontend-secret: d21-client-ca
spec:
  parentRefs: [{name: direct-gw, sectionName: https}]
  hostnames: [cert.example.com]
  rules: [{backendRefs: [{name: web-a, port: 80}]}]
YAML
cert_ingress() {
  kubectl -n web get ingress -o json |
    jq -c '[.items[] | select(.metadata.annotations["parent-http-route"]=="needs-cert")][0] // empty'
}
has_cert_ingress() { [[ -n "$(cert_ingress)" ]]; }
cert_notes() { # what the pods noted on the route's Ingress
  cert_ingress | jq -c '[.metadata.annotations | to_entries[]
                         | select(.key | startswith("loxilb.io/client-cert-conflict.")) | .value | fromjson]'
}
cert_noted() { [[ "$(cert_notes | jq 'length')" -gt 0 ]]; }
cert_event() {
  kubectl -n web get events -o json --field-selector \
    "involvedObject.kind=Ingress,involvedObject.name=$(cert_ingress | jq -r .metadata.name),reason=ClientCertConflict" |
    jq -e '.items | length > 0'
}
cert_body() { curl -sk --max-time 3 --resolve "cert.example.com:$TLS_PORT:$VIP" "https://cert.example.com:$TLS_PORT/" | head -c 5; }
poll 30 has_cert_ingress
check "the route has its Ingress" "$(has_cert_ingress && echo yes)" "yes"
if poll 30 cert_noted; then
  ok "a loxilb-ingress pod notes on the Ingress that it leaves its HTTPS paths out"
  # The Ingress the port follows is named by the route it was made for.
  OWNER=$(cert_notes | jq -r '.[0].owner')
  FOLLOWS=$(kubectl -n "${OWNER%/*}" get ingress "${OWNER#*/}" -o json 2>/dev/null | jq -r '
    .metadata as $m
    | if $m.annotations["gateway-api-controller"] == "loxilb.io/loxilb" and ($m.annotations["parent-http-route"] // "") != ""
      then "HTTPRoute \($m.annotations["parent-http-route-namespace"] // $m.namespace)/\($m.annotations["parent-http-route"])"
      else "Ingress \($m.namespace)/\($m.name)" end')
  CERT_WANT="True/Accepted/Accepted; listener https: loxilb-ingress does not install its HTTPS paths: port 443 follows the client certificate setting of ${FOLLOWS:-Ingress $OWNER}, and this route asks for a different mode"
  cert_told() { [[ "$(route_cond needs-cert Accepted)" == "$CERT_WANT" ]]; }
  poll 15 cert_told
  check "the route is accepted, and says what is left out and whose setting the port follows" "$(route_cond needs-cert Accepted)" "$CERT_WANT"
  [[ "$(cert_body)" != web-a ]] && ok "the host is not served meanwhile" || bad "the host is not served meanwhile" "it is"

  kubectl -n web annotate httproute needs-cert loxilb.io/mtls-frontend-mode- loxilb.io/mtls-frontend-secret- >/dev/null
  cert_served() { [[ "$(cert_body)" == web-a ]]; }
  cert_quiet() { [[ "$(route_cond needs-cert Accepted)" == True/Accepted/Accepted ]]; }
  poll 30 cert_served
  check "without the annotations the host is served" "$(cert_body)" "web-a"
  poll 15 cert_quiet
  check "and the route's status says no more of it" "$(route_cond needs-cert Accepted)" "True/Accepted/Accepted"
  check "the pods' notes are off its Ingress" "$(cert_notes | jq 'length')" "0"
elif cert_event >/dev/null 2>&1; then
  note "loxilb-ingress leaves the route's HTTPS paths out and does not note why on its Ingress (an image from before its #38): the route's status is not checked"
else
  bad "the route's Ingress is left out for the port's setting" "no note and no ClientCertConflict event after 30s"
fi
kubectl -n web delete httproute needs-cert >/dev/null
kubectl -n web delete secret d21-client-ca >/dev/null
no_cert_ingress() { ! has_cert_ingress; }
poll 20 no_cert_ingress
poll 20 tls_served
check "direct-gw's HTTPS listener is served as before" "$(tls_served && echo yes)" "yes"

echo
if [[ $fails -eq 0 ]]; then
  echo "SCENARIO-e2e-direct [OK]"
  exit 0
fi
echo "SCENARIO-e2e-direct [FAILED] ($fails check(s))"
exit 1
