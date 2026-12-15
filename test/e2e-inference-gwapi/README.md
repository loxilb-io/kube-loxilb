# e2e-inference-gwapi — InferencePool end to end

Proves the [Gateway API Inference Extension](https://gateway-api-inference-extension.sigs.k8s.io/)
path all the way down: an `InferencePool` referenced from an HTTPRoute becomes a LoadBalancer
Service, which becomes an **inference rule on a real loxilb-inference-gateway**, which then serves
a request.

Where [test/wire-compat](../wire-compat/README.md) asks *"did the payload change?"* against a fake
peer, this asks *"does the whole thing work?"* against the real one.

## Topology

```
   e2e-net 12.12.12.0/24 (docker network; the host is 12.12.12.254)
     │
     ├─ igw1      12.12.12.1    loxilb-inference-gateway under test
     │                          REST :11111, VIP 12.12.12.1:8080 - all traffic checks
     ├─ igw2      12.12.12.2    a second peer, replaced, paused and downgraded by the
     │                          credential checks; only its REST state is checked
     ├─ e2e-oidc  12.12.12.10   stand-in OIDC provider: discovery document and JWKS
     ├─ e2e-pg    12.12.12.11   PostgreSQL, the gateways' API-key store
     └─ k3d node  12.12.12.128+ pods 10.42.0.0/16, services 10.43.0.0/16
```

The gateways run as containers beside a one-node k3d cluster on one docker network, which is how
the loxilb cicd scenarios model an external load balancer. kube-loxilb runs in the cluster and is
given both gateways (`--loxiURL`), so every rule goes to both. Endpoints are **pod** addresses -
`usepodnetwork` is imposed by the controller - so each gateway is given a route into the cluster
network through the node. Without it the rule is programmed and every endpoint is unreachable.

igw2 is given the same rules as igw1. A gateway refuses a fullproxy rule whose address it cannot
bind - unless it is a cluster standby, which kube-loxilb without `--setRoles` does not make it - so
igw2 holds the VIP on `lo` with `arp_ignore=1`: it can bind the listener, and the VIP's traffic
still reaches only igw1. That is each gateway holding the VIP as with BGP anycast, without the
announcement. igw2 serves nothing; it is there to be the peer that goes away, comes back empty, or
cannot hold a rule.

Both gateways use the PostgreSQL API-key store (`--aikey-db-*`), bootstrapped with the gateway's own
`scripts/aigw-db-bootstrap.sql` as its `cicd/ai-jwtauth` scenario does. A gateway without a store
verifies a token and then answers `503 policy_store_unavailable`: its QoS stage fails closed on an
identity it has no store to look up, so JWT alone is not a working configuration.

Model servers are `socat` answering with their own pod name. The banner is the delivery proof:
it identifies which endpoint actually served the request, which metrics alone cannot.

## Requirements

`docker`, `k3d` (v5), `kubectl`, `jq`, `curl`, `git`, `python3` with `pyyaml`, `pyjwt` and
`cryptography` (the token minting), and passwordless `sudo` (`nsenter` for the gateways' routes and
sockets - the gateway image has no `ip`). The host needs to be free of other loxilb cicd runs - the
scenarios use fixed container names - and of anything else on 12.12.12.0/24.

The gateway image is built from a loxilb-inference-gateway checkout by `build-igw.sh`, which
leaves the checkout's working tree alone; `IGW_IMAGE` names one instead. The credential checks
also need a gateway build **without** the credential features for igw2 to be downgraded to
(`IGW_OLD_IMAGE`, a local image); without it check A7 is skipped. `build-igw.sh` also copies the
API-key store's bootstrap script out of the same commit; the store runs from `postgres:18.6`.

The Endpoint Picker checks (5-6d, including 5c) also need `go`, a loxilb-inference-gateway checkout in `EPP_SRC`
(its `cmd/epp-fake` becomes the stand-in picker), and an `IGW_IMAGE` whose `GET /version` lists
`"epp"` in `features`. Without either, those checks report `[SKIPPED]` and the rest still run.
The Endpoint Picker is not in loxilb-inference-gateway `main` yet; it is in the
`inhogog2/loxilb-inference-gateway` fork's `codex/epp-phase1` branch, built as
`nxinho/loxilb-epp:epp-cluster8`. That build lists only `"epp"`, so `run.sh` skips the credential
checks with it, and its store schema need not match the bootstrap script here, so it runs without
the API-key store. The stand-in picker is built from 2fb1f39e, the commit the image's code is from
(the image itself was built without git information):

```bash
git clone -b codex/epp-phase1 https://github.com/inhogog2/loxilb-inference-gateway _work/epp-src
git -C _work/epp-src checkout 2fb1f39e
IGW_IMAGE=nxinho/loxilb-epp:epp-cluster8 IGW_KEYSTORE=no EPP_SRC=$PWD/_work/epp-src ./run.sh
```

Use `epp-cluster8`, not `epp-cluster7`: the earlier build of the same code aborts on deleting any L4
rule (`*** stack smashing detected ***` in `llb_del_map_elem_wval`), which here is the Gateway's own
ingress Service giving its listener to a pool. `GW_LBMODE=fullproxy` - the Gateway, and so its
ingress Service, created as fullproxy - kept the run going on that build.

## Run

```bash
IGW_REPO=~/go/src/loxilb-io/loxilb-inference-gateway ./build-igw.sh   # gateway image, once per commit
./run.sh             # everything below, detached; results in _work/results/<timestamp>/
```

`run.sh` survives the terminal that started it. It tears down any previous testbed, runs
`config.sh`, `validation.sh`, `validation-auth.sh` - only when the gateway lists both credential
features, and reported as skipped otherwise - and `validation-direct.sh`, collects diagnostics, and writes
`summary.txt` - what was tested, each stage's exit code, every `[FAIL]` and `[NOTE]` line, and
`RESULT: PASS|FAIL` - then `done`. `_work/results/latest` points at the newest run. The testbed is
left up afterwards; `KUBECONFIG=_work/kubeconfig` reaches it.

By hand:

```bash
./config.sh            # ~5 min: kube-loxilb images, network, gateways, OIDC stub, k3d, CRDs, fixtures
EPP_SRC=~/src/loxilb-inference-gateway IGW_IMAGE=<gateway with "epp"> ./config.sh   # with the picker
./validation.sh        # checks 1-9
./validation-auth.sh   # checks A0-A12, after validation.sh
./validation-direct.sh # checks D0-D21, last: it turns on --gatewayAPIDirectRoutes
./rmconfig.sh          # teardown; images are kept
```

loxilb-ingress, which serves what a Gateway hands it through its ingress Service, is deployed
from `manifest/gateway-api/loxilb-ingress-deploy.yml` at `KLB_REV`, as that manifest has it: in
kube-system, from a local image (`LOXILB_INGRESS_IMAGE`, default
`ghcr.io/loxilb-io/loxilb-ingress:latest`). `LOXILB_INGRESS_MANIFEST` names another manifest to
deploy it from, such as that of the loxilb-ingress checkout an image was built from. The
manifest's pod template says what the image reads of an Ingress's annotations
(`loxilb.io/ingress-features`), and kube-loxilb goes by it: `LOXILB_INGRESS_FEATURES=` (empty) is
for an image that does not read `loxilb.io/forwarded-for`, one built before 2026-12-15.

kube-loxilb is built from a clone at `KLB_REV` (default `HEAD`), not from the working tree, and
tagged by commit, so a rerun at the same commit reuses the image. `KLB_OLD_REV` (default
`f4a687d`, before rule ids) is built too, for the upgrade check.

Useful variables: `IGW_IMAGE`, `IGW_OLD_IMAGE`, `LOXILB_INGRESS_IMAGE`, `LOXILB_INGRESS_MANIFEST`, `LOXILB_INGRESS_FEATURES`, `KLB_REV`, `KLB_OLD_REV`, `SKIP_BUILD=1` (fail
rather than build), `IGW_KEYSTORE=no` (no API-key store), `GW_LBMODE` (the Gateway's lbmode),
`K3S_IMAGE`, `GIE_VERSION`,
`GWAPI_VERSION`, `VIP_POOL`, `EPP_SRC`, `EPP_IMAGE` - see `env.sh` for the rest.

## What is asserted

| # | Check | What it proves |
|---|---|---|
| 1 | `vllm-qwen3-inference` Service exists with the expected annotations, selector and ports | the pool was translated, and `lbmode: fullproxy` / `usepodnetwork: yes` were imposed |
| 2 | it carries the gateway's address | the pool was attached to the Gateway the HTTPRoute names |
| 3 | loxilb has a rule on the VIP with `sel=8`, `mode=4`, `model_name`, endpoints = pod IPs | **the flavor was detected and the gateway-only fields were not stripped** — 8 (CHWBL) and 4 (fullproxy) exist only on the inference gateway |
| 3a | the rule carries `path_prefix` and `path_match_mode`, and no `host` - or the VIP as its `host` on a gateway that does not list `wildcard_host` | the proxy looks a pool up by that key; a rule without the path reads back correctly and answers `model_unavailable` to everything, and one with a host answers every other `Host` `503 no_route` |
| 3b | exactly one rule on the VIP:port, and no `<gw>-ingress-service` for that listener | the Gateway's own ingress service yields a listener an InferencePool claims — two rules on one address and port is a race over which the data plane binds |
| 3c | a socket is bound on the VIP:port inside the gateway | `mode=4` is only real if fullproxy bound. A rule that failed to bind reads back over REST exactly like one that worked |
| 4 | `status.parents[]` carries Accepted / ResolvedRefs under the Gateway, in one entry under the GatewayClass's controllerName `loxilb.io/loxilb` and none under `loxilb.io/kube-loxilb` | the controller reports, under the right parent, and under the name the Inference Extension asks of a Gateway parent |
| 4a | the pool's and its Service's `resourceVersion` stay put for 15 s (up to three tries while the testbed settles) | the controller does not rewrite what has not changed; each status write used to queue the pool again, rewriting both every couple of seconds |
| 4b | a hand-written `loxilb.io/epp-endpoint` on a pool without `endpointPickerRef` reaches neither the Service nor the rule | the picker's address belongs to the spec; an annotation cannot switch one on |
| 4c | an entry under `loxilb.io/kube-loxilb`, as builds before this one wrote, added to the pool's status, is gone after the next reconcile, and the entry under `loxilb.io/loxilb` stays | an upgrade leaves no entry under the old name behind |
| 4d | the GatewayClass is Accepted True with the reason Accepted at its generation; a change of its spec moves `observedGeneration`, not `lastTransitionTime` | the GatewayClass condition is set whole, not left Pending under a True status, and moves only when its status does |
| 5 | a `FailClose` pool naming the `epp` Service: Accepted and ResolvedRefs True, the rule's `eppEndpoint` is that Service's cluster IP, and every request is answered by the one pod the picker names | the reference was resolved to an address the gateway dials, and the gateway follows the picker rather than its own selection |
| 5b | with the picker scaled to 0 the pool answers `503 epp_unavailable`, and follows the picker again once it is back | FailClose is enforced, and recovery needs no reprogramming |
| 5c | with `loxilb.io/epp-timeout-ms: "1000"` on the pool and the picker in `-mode hang`, the rule carries `eppTimeoutMs: 1000` and the 503 comes back after about a second, well under the 3000 ms default | the deadline, which has no API field, reaches the gateway and is the one applied |
| 6 | switched to `FailOpen` with a picker Service that does not exist: ResolvedRefs False / InvalidExtensionRef, no `eppEndpoint` on the rule, requests still served | an unresolvable reference falls back as FailOpen declares |
| 6b | creating that Service puts its address on the rule | the Service watch: nothing about the pool changed |
| 6c | recreating it with a new cluster IP moves the rule to the new address | the address is followed, not cached |
| 6d | switched to `FailClose`, deleting the Service keeps the pool's Service and rule, points the rule's `eppEndpoint` at `127.0.0.1:1`, and requests get `503 epp_unavailable` | an unresolvable reference is not served when FailClose forbids it, and clients get the 5xx the Inference Extension's conformance expects rather than a refused connection |
| 6e | the picker's pool, with no model, beside the main pool on the same listener: a rule for each on the VIP:port, both Services on the listener's address, and requests for qwen3-32b and for any other model both answered by a pool pod | pools on one listener share its address and port, and are told apart by model |
| 7 | deleting the route deletes the Service **and its loxilb rule** | ownership is tracked and cleaned up; a rule keyed by host and path is not reachable by the L4 tuple alone |
| 8 | a request naming the model is answered by one of the pool's pods, and one naming another model is not | the rule carries traffic, and `model_name` selects rather than decorates |
| 8a | with gateways that list `wildcard_host`: the same request with `Host` a name, the name and a port, and the VIP is answered by a pool pod each time, and one naming another model under the name is not. With gateways that do not, only the VIP as `Host` is asked for | a client reaches the listener by a DNS name, through NAT or behind another proxy, and its `Host` is then not the VIP; the rule names no host so that it serves them all, and the model still selects |
| 9 | deleting the pool's route leaves no pool rule on the VIP:port (the Gateway's own ingress Service takes the listener back, and its rule is left out) | `model_name` is part of loxilb's rule key and has to be sent on the delete — get it wrong and the rule outlives its Service, still bound and still answering |

### Credential checks (`validation-auth.sh`)

Tokens come from `oidc-stub.py`: RS256, `iss` the stub's realm, `aud` `kube-e2e`, `tenant_id`,
and `realm_access.roles` carrying `model:<name>` - the claims a Keycloak realm gives and the
gateway's defaults read.

| # | Check | What it proves |
|---|---|---|
| A0 | both peers list `api_key_auth` and `jwt_auth_profile` in `/version` | the testbed is what the rest assumes |
| A1 | rules made by a kube-loxilb from before rule ids get, once it is upgraded, a UUIDv5 id per port, the same on both peers and across a restart - with no rule deleted or re-added on the way | the id is bound in place by a replace; each port of a Service is its own rule |
| A2 | a pool naming a profile with no `JWTAuthProfile`: `ProfileNotFound` on the pool and Service, no rule on either peer | a rule is not sent ahead of its profile |
| A3 | the `JWTAuthProfile` is `Programmed`, holds its finalizer and is on both peers; the rule then follows with `api_key_auth`/`jwt_auth_profile` and the same id on both | the profile reaches every peer before the rule naming it - the gateway refuses the rule otherwise |
| A4 | through the VIP: a token with the model's role is served by a pool pod; no token 401, another model's role 403, another key's signature 401, another audience 401 | the policy reached the data plane, and against the stub's keys |
| A5 | the rule deleted from igw2 over REST is put back, with its id, on the next reconcile, and `RuleMissing` is reported | a rule lost behind kube-loxilb's back is found and restored |
| A6 | igw2 replaced by a fresh container - no snapshot - gets the profile and then the rule, without kube-loxilb restarting | a returning peer gets what its rules need first |
| A7 | igw2 downgraded to a build without the features: `AuthNotSupported` on the pool and Service, the rule is not sent there, plain rules still are, igw1 is unaffected; upgraded again, it gets the profile and the rule | a peer that would serve the rule unauthenticated never gets it; the features are read again when the peer comes back |
| A8 | with igw2's REST port dropped, the pool's credential annotations are removed: igw1 loses the policy at once; once igw2 answers again, its rule - sent without the policy, which the gateway keeps - is found on read-back and re-added without it | a replace that omits `api_key_auth` keeps the stored one, and the read-back is what catches it on a peer that missed the change |
| A9 | a second pool on the same listener declaring no policy is held with `ListenerAuthConflict`; once the older pool goes, it takes the listener and is served without a token | the oldest pool's policy holds a listener, and the one that yielded is released |
| A10 | deleting the `JWTAuthProfile` while a rule names it: `ProfileInUse`, kept on both peers and still served; once nothing names it, it goes from both peers and from the cluster | the finalizer keeps a profile in use, and lets it go after |
| A11 | two open pools on one listener are given `jwt`/`kc` in one command and then have it removed: each time all four rules carry the new policy in under 2s, with no `LoxiLBRejected` on either pool, and requests follow | a rule the gateway refuses while the listener's other rules still declare the old policy is sent again once their pool has had its sync, not after the backoff, and is not reported |
| A11b | the younger of two pools on one listener is given a `connection-limit`: it gets `ListenerSettingConflict` naming the annotation and both values, its rule is taken back from both peers, and the older pool is still served; once the older pool declares the same limit, all four rules carry it and both models are served; both pools drop it in one command, with no `LoxiLBRejected` in any of it | the oldest pool's connection limit and timeouts hold a listener: a pool declaring others is not sent, on a gateway that would refuse the rule and on one that would take it, and is served again once they agree |
| A12 | no pool rule left on the VIP:port on either peer | everything the checks created is removed |

A7 also reports, as a `[NOTE]`, whether the old build keeps the rule ids it is sent: one that does
not has each rule re-added once after it is installed, when it is read back by id.

Check 3 is the one that would have caught a payload regression on a real peer, and checks 5 and 5b
the ones that would catch the picker being dropped on the way to the gateway. 3a, 3b and 3c all exist because of failures this scenario
found the first time it ran; 7's rule assertion and 9 exist because creating the routing key in 3a
made every inference rule undeletable, and nothing here noticed.

### Direct HTTP routes (`validation-direct.sh`)

`fixtures/direct-gateway.yaml`: a Gateway `direct-gw` on the testbed's one address with an HTTP
listener on 8090 and an HTTPS one on 8453. `fixtures/direct.yaml`: routes to `socat` backends that
answer with their pod name. The Gateway is applied after its routes, and the selector-less backend's
EndpointSlice after the Gateway, so that the HTTP port starts on the ingress Service, its L4 rule
installed, and moves to the rules.
`direct-gw` is in `web`, not in loxilb-ingress's namespace, and asks for the `onearm` lbmode: the
testbed is one L2 segment, where a node answers the client directly unless the ingress Service's
L4 rule takes the client's address.
It runs last because it turns on `--gatewayAPIDirectRoutes`, which the build `validation-auth.sh`
downgrades to does not know.
A loxilb-ingress pod that reports which Ingresses it has installed (label
`loxilb.io/programmed-report: "v1"`) is waited for when a port goes back to the ingress Service
(D11). With pods that do not, as a loxilb-ingress image or manifest from before its #21 has them,
that wait is skipped, and D11 notes the requests it then misses rather than failing on them.
D21 checks what a route is told of an Ingress whose HTTPS paths loxilb-ingress leaves out when the
pods note it on the Ingress, under `loxilb.io/client-cert-conflict.<pod>`. With an image from before
loxilb-ingress's #38, which does not, D21 notes that and checks no status.
D13 checks the answers of rules without endpoints when both gateways list `no_endpoint_rule` in
their version features. With gateways that do not, the rules are not sent, and D13 notes what
answers their requests instead.

| # | Check | What it proves |
|---|---|---|
| D0 | kube-loxilb rolls out with `--gatewayAPIDirectRoutes` | the flag is accepted with the Gateway API on |
| D1 | the fixtures, a TLS Secret, `shop-api-dup` - younger than `shop-api`, the same host and path once its trailing slash goes - two hand-written EndpointSlices that serve the selector-less `web-manual`'s port on two target ports, then the Gateway; once the ingress Service's L4 rule for the HTTP port is on igw1, one of those slices goes - until then one rule cannot hold `web-manual`'s endpoints, so that route's rule is not installed and the port cannot move (a rule without endpoints would not hold it: where the gateways list `no_endpoint_rule`, it is installed) | the inputs the rest reads, and a port that has to move off an installed L4 rule |
| D2 | one Service per served host and path - three - controlled by `direct-gw` and each reporting the address as installed, in the zone's hostname form | the programmer writes a rule per pair, and the pair `shop-api-dup` lost is not written twice |
| D3 | on both gateways, only the `host\|path\|prefix` fullproxy rules on VIP:8090 - no L4 rule of the ingress Service left; `/api`'s endpoints are web-a's pods on the target port, `manual.example.com`'s the hand-written ones | the ingress Service's rule goes with the port it let go, and the rule's endpoints come from the backend's EndpointSlices, not a selector |
| D4 | the ingress Service keeps only 8453 and is controlled by `direct-gw`; no Ingress for the HTTP listener, one for the HTTPS one; in the log, the HTTP port's L4 rule is released off the gateways before the ingress Service's ports change, and the port never leaves with that rule on; the ingress Service has no selector and its EndpointSlice names the loxilb-ingress pods in kube-system; `secure.example.com` over HTTPS on 8453 reaches web-a through them | a listener served directly leaves the Ingress path once its rules are installed, and its L4 rule first: the gateway serves that rule ahead of the host and path rules, and once the port is off the Service its node port is closed; HTTPS still takes the Ingress path, and a Gateway outside loxilb-ingress's namespace is served there |
| D4b | with a second rule in the HTTPS route, to `web-down`, which has no endpoints, `secure.example.com/` is still answered; a request for that rule, through loxilb-ingress and directly, is noted unless it gets a 5xx | loxilb-ingress installs the paths it can resolve (its #22); a request for a rule with no endpoints is taken by a shorter path instead of getting the 503 Gateway API asks for, as loxilb-ingress has no rule that answers so, nor has the gateway unless it lists `no_endpoint_rule` (D13) |
| D5 | `/api/items` reaches web-a, `/cart` and `/apiary` web-b, `manual.example.com` its hand-written endpoints; an unknown host and the header-match route's host get 503 | path prefixes match by segment, and what a rule cannot hold is not served broadly |
| D6 | `shop-api-dup` is not Accepted (`UnsupportedValue`, served for `web/shop-api`), nor is `headers`; `shop-api` is; `direct-gw` is Programmed | routes say why they are not served, and the Gateway reports the listener as programmed |
| D7 | scaling web-a to one moves the `/api` rule to it; moving the hand-written EndpointSlice moves `manual.example.com` | endpoint changes are followed without the route changing |
| D7b | `shop-api` switched to `Exact` and back: on both gateways the `/api` rule is `exact` with no `prefix` rule left, `/api` reaches web-a and `/api/items` web-b; then `prefix` again; the ingress Service's ports do not change meanwhile | a rule is sent again when its route changes, and the one before is deleted: the gateway keys a rule by its match mode too; the port stays with the direct routes while one of their rules changes |
| D8 | a hand-made Service with the rule label and annotations but no controlling Gateway gets `GatewayRouteRefused`, and no rule | a rule's host and path are only taken from a Service its Gateway controls |
| D9 | deleting `manual` removes its rule and answers 503; the other two stay; the ingress Service's ports do not change | a rule goes with its route, and the port stays with the others |
| D10 | kube-loxilb restarted with igw2's REST port dropped: while igw2 has not said what it is, the ingress Service keeps 8453 only, the two rule Services and igw1's rules stay, `/api` is served; once igw2 answers, it has the rules | a peer that has not reported yet does not take the direct routes down |
| D11 | an HTTPS listener added on 8090 sends the port back to the ingress Service: its L4 rule is on both gateways and the rule Services go; in the log, with loxilb-ingress pods that report, the L4 rule goes to the gateways once they have the port's Ingresses, and the rule Services go once both gateways have the L4 rule; requests to `back.example.com`, sent on new connections all the while, are each answered; removed, the port comes back to the direct routes, its L4 rule released before it leaves | a port goes back when it cannot be served directly, served by its direct rules until loxilb-ingress has its Ingresses and the gateways its L4 rule; a port added to a Service gets its rule |
| D12 | loxilb-ingress is restarted under HTTPS requests on new connections: with its readinessProbe, none sent after the new pod is ready goes unanswered; how many went unanswered while it restarted is noted | a loxilb-ingress pod is ready, and named by the ingress Service's endpoints, once it serves (its #22); with one pod, as here, nothing answers while it restarts |
| D13 | a route on `shop.example.com` with `/down` to a Service without endpoints, `/missing` to one that does not exist and `/foreign` to one in `default` no ReferenceGrant permits: with gateways that list `no_endpoint_rule`, the three rules are installed without endpoints, on both gateways `/down` with status 503 and the others 500, and their requests get those; the route is Accepted, and ResolvedRefs names the two invalid backends; `/down` given endpoints is served by them, and answered 503 again once they go. With gateways that do not, `/down` and `/missing` have rule Services that are not installed and `/foreign` none. Either way the HTTP port stays direct and `/api` is served | a request the spec answers with a 5xx - 503 for a backend without ready endpoints, 500 for an invalid one - gets it from the gateway instead of from the longest other prefix of its host, and the rule stays while its endpoints come and go |
| D14 | a route in `web-other` on the HTTPS listener, to a selector-less Service there whose EndpointSlice names web-b's pods, with an Ingress for it as builds before this one made in `web-other`: once the listener takes routes from all namespaces, the route's Ingress is in `web`, names `web-other` as its backend's namespace, carries `web-cert` and not the route's `loxilb.io/mtls-frontend-mode`; the old Ingress goes and none is left in `web-other`; the route is Accepted and says what its Ingress leaves out; `secure.example.com/other` over HTTPS reaches web-b and `/` still web-a; taken back to its own namespace, the listener drops the route (NotAllowedByListeners) and the Ingress in `web` goes | an HTTPS listener serves a route from another namespace with the certificate in the Gateway's: loxilb-ingress reads an Ingress's Secrets from the Ingress's namespace, so the Ingress is in the Gateway's, and what a route's annotations would name there is not carried |
| D15 | a route for `*.wild.example.com` and one for `x.wild.example.com/api` on the HTTP listener: with gateways that list `wildcard_host`, both have the wildcard's rule, `a.wild.example.com` and `a.b.wild.example.com` reach its backend, `x.wild.example.com/api` the exact route's and `x.wild.example.com/other` the wildcard's, `wild.example.com` none; with gateways that do not, only the exact route has a rule Service, and the wildcard route, with nothing else for the listener to serve, is not accepted there: its status says its wildcard is not served directly. Either way the HTTP port stays direct | a wildcard hostname is a direct rule only where every gateway matches it as Gateway API does: by suffix, after the exact host, going on to it when the exact host has no rule for the path |
| D16 | two routes for `dup.example.com/` on the HTTPS listener, the older to web-a and the younger to web-b: the younger is not accepted, its status naming the older as the one the pair is served for; only the older has an Ingress for the host, and for 40 s every request reaches web-a. Once the older route goes, the younger one has the pair within 10 s, is accepted, and its Ingress is the host's only one | a host and path two routes ask for goes to the older one, as Gateway API orders them, also through loxilb-ingress, which keeps one rule for a pair whichever Ingress it came from |
| D17 | one route for `inr.example.com` on the HTTPS listener with a PathPrefix `/x` to web-b, an Exact `/x` to web-a, a PathPrefix `/t/` to web-b, and a rule without matches split between web-a and web-b: its Ingress has `/x` (Prefix) to web-b, `/t` to web-b and `/` to web-a, once each; the route is accepted, and its status says the Exact `/x` and the split are left out; for 40 s `/x`, `/x/s`, `/t` and `/t/s` reach web-b and `/` web-a, and loxilb-ingress does not make the Ingress's rules again | a route's Ingress asks loxilb-ingress for each host and path once, as the gateway keeps one rule for it: a PathPrefix match rather than an Exact one, as its rule serves the Exact match's path too; a PathPrefix with a trailing slash as the gateway compares it; one backend for a rule that splits its traffic |
| D18 | on the HTTP listener (direct rules) and on the HTTPS one (loxilb-ingress), each with a host of its own: an older route with a PathPrefix `/keep` and a younger one with an Exact `/y` to web-b, which is served. The older route then asks for a PathPrefix `/y` to web-a: `/y` and `/y/s` reach web-a for 5 s, the younger route is not accepted and its status names the older one, which is accepted with nothing left out. The older route goes: `/y` reaches web-b, `/y/s` gets 503, and the younger route is accepted with nothing left out. A third, youngest route asks for a PathPrefix `/y`: it is not accepted, naming the Exact match's route, and `/y` stays with web-b; once that route goes, `/y` and `/y/s` reach web-a and the third route is accepted. The HTTP port stays direct | a host and path that two routes ask for with matches of different types goes to the older route, whichever match it has: the gateway keeps one rule for the pair, and an Exact match served first would take the older PathPrefix's longer paths with it. A route's status follows when another route takes its path or leaves it one, also on a direct port. The HTTPS half needs loxilb-ingress of 2026-11-30 or later, which waits for the other route's rule to go before it installs a rule of the other type |
| D19 | the Gateway Run:ai's documents ask for, in namespace `runai` with `allowedRoutes` from every namespace added: three HTTPS listeners on port 443 for `rai.example.com`, `*.rai.example.com` and `*.runai-inference.rai.example.com`, each with its certificate. And the routes Run:ai makes, none with a `sectionName`, in four namespaces: the control plane's and the cluster API's with a `ResponseHeaderModifier`, Knative's with a wildcard hostname and no matches, a workload's by host and by path, a NIM's by path with a `URLRewrite`. The Gateway and its listeners are programmed; every route is accepted, the ones with filters saying those are not applied; each route's Ingress is in the Gateway's namespace with its listener's Secret; each host and path reaches its backend, whose Service port is not its pods'; each host is offered its listener's certificate; upgrade requests to the cluster API and to a workload get 101 from them; the backend gets `X-Forwarded-Proto` and `X-Forwarded-Host`, and a 16 MiB upload with `Content-Length` whole. A 16 MiB chunked upload is answered where loxilb-ingress is built on a gateway after v0.9.9.2, as from 2026-12-08, and is a `[NOTE]` on an earlier one. A `[NOTE]` each for what the gateway under loxilb-ingress does not do yet: the response headers and the path rewrite. `X-Forwarded-For`: with nothing asking for it the backend gets the one the client sent. With `loxilb.io/forwarded-for: "true"` on the Gateway, where every loxilb-ingress pod lists `forwarded-for` in `loxilb.io/ingress-features`: each of the Gateway's Ingresses is annotated; the backend of every route gets one `X-Forwarded-For`, an address and not the client's (a `[NOTE]` says which), and `X-Forwarded-Proto` and `X-Forwarded-Host` in place of the client's; a route annotated `false` is left out while the routes beside it, on its host and on another, are not; while that route's annotation changes five times no request to the route beside it goes unanswered, and a `[NOTE]` counts the ones to the route itself; while loxilb-ingress restarts, its one pod on its way out and none to list anything, the Ingresses keep the annotation and no request is answered with the client's `X-Forwarded-For`; a pod that stops listing `forwarded-for` takes the annotation off the Ingresses, the route says so and names the pod, and it is back once the pod lists it again; the annotation gone from the Gateway, everything is as before. Where no pod lists it (`LOXILB_INGRESS_FEATURES=`), the Ingresses are not annotated and the route says so. Last, an InferencePool and its route on the inference listener (`fixtures/runai-pool.yaml`): the route is not accepted (`UnsupportedValue`, the listener is HTTPS), the pool is not accepted under the Gateway (`HTTPRouteNotAccepted`) and has no Service, the ingress service keeps port 443, and every host answers as before | Run:ai's Gateway API mode is served through loxilb-ingress as its documents set it up, but for `allowedRoutes`, which they leave out and routes in other namespaces need. A pool's rule terminates no TLS, so a pool is not served on an HTTPS listener and takes nothing from the hosts that share its port |
| D19b | `loxilb.io/forwarded-for: "true"` on direct-gw, whose HTTP listener's routes are served by direct rules: such a route's `Accepted` condition says it is not applied, as the listener is served by direct rules, which are sent without it; the HTTPS listener's Ingress is annotated where the loxilb-ingress pods list `forwarded-for`; both listeners are served as before; the annotation gone from the Gateway, the route says nothing of it and the Ingress and the ingress service are without it | `X-Forwarded-For` is loxilb-ingress's to write. A rule kube-loxilb sends the gateways itself is sent without it, and the route is told rather than left to find out |
| D20 | direct-gw's HTTPS listener, behind an L4 rule of its ingress service on each gateway. The Gateway takes `loxilb.io/timeout` after the Service was made: the Service has it and each gateway's rule has the timeout, and the listener is served; the Gateway drops it: it is off the Service and out of the rules. A `loxilb.io/` annotation put on the Service by hand goes, and another annotation there stays. The Gateway asks for `loxilb.io/external-traffic-policy: Local`: the Service has `Local` and a health check node port, the rule keeps the node of loxilb-ingress, and 20 requests over 10 s are answered. A value that is no policy leaves `Cluster` and is said in an event on the Gateway. A policy set on the Service by hand is set back. The Service's labels name the Gateway and kube-loxilb, and one of them taken off by hand is back; an event on the Service says what was set back and which Gateway sets it | a Gateway's `loxilb.io/` annotations and the traffic policy it asks for are its ingress service's for as long as the Service is there, not only when it is made, and the Service says so to who changes it by hand |
| D21 | a route on the HTTPS listener with `loxilb.io/mtls-frontend-mode: required` and a client CA Secret, younger than the listener's other routes, none of which asks for a client certificate: with a loxilb-ingress that notes it (its #38), the route's Ingress carries a pod's `loxilb.io/client-cert-conflict.<pod>`, the route is Accepted, and its message says loxilb-ingress does not install its HTTPS paths and names the route whose setting port 443 follows; its host is not served. Without the annotations the host is served, the message is back to `Accepted` and the notes are off the Ingress | a route learns from its status that loxilb-ingress leaves it out for the client certificate setting of its one HTTPS port, and which route to look at; kube-loxilb reads only what the pods wrote, and stops saying it once they take it back |

An upper-case `Host` is served from gateway v0.9.9.2, which compares hosts without case. On an
earlier gateway it gets 503, which is reported as a `[NOTE]`.

## Notes

- **The VIP is the gateway's own address.** fullproxy binds a socket to it, and an address loxilb
  owns only as a `/32` rule device cannot be bound - `bind failed Cannot assign requested address`,
  after which the rule exists, reads back correctly, and nothing listens. `VIP_POOL` defaults
  accordingly.
- **The banner is the proof.** Model servers answer with their own pod name, so check 8 can say
  which endpoint served. A 200 alone would not separate "routed to a pod" from "answered by the
  proxy".
- **The picker is reached at its cluster IP.** The gateway runs outside the cluster, so config.sh
  routes the service CIDR (`SVC_CIDR`, k3s default `10.43.0.0/16`) to the node, where kube-proxy
  DNATs it - the same route any loxilb outside the cluster needs.
- **kube-loxilb looks at the rules on a reconcile.** A5 touches the Service (an annotation outside
  `loxilb.io/`) to get one; without an event, a rule deleted from a peer stays missing until the
  next one.
- **A profile is deleted up to two minutes after its last rule.** While a rule names it the
  gateway refuses the delete, and kube-loxilb retries with backoff up to 120 s apart.
- **A8 drops igw2's REST port rather than pausing it.** A paused container's kernel still accepts
  connections, and requests sent meanwhile run the moment it resumes - the peer misses nothing.
  A8 also notes, as `[NOTE]`, how long a sync of the pool's Service took while igw2 did not answer.
- **Older gateway images start a shell.** `env.sh` always names the loxilb binary as the
  entrypoint, so a build of either kind can stand in for igw2.
- The stand-in picker serves a self-signed certificate, as the llm-d EPP does, so the gateway's
  default transport (TLS without verification) is what is exercised.
- The Inference Extension CRDs are installed at **v1.6.0**: `endpointPickerRef` is required in
  v1.5.0 and earlier, so the pools here - which omit it - would be rejected by the API server.
- `sel` and `mode` are asserted numerically on purpose. Names are a client-side convenience;
  the number is what goes on the wire and what loxilb acts on.
