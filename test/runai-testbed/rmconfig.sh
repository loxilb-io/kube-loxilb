#!/bin/bash
# Tear down what config.sh created, and Run:ai with it.
#
#   ./rmconfig.sh         # the cluster, the containers, the network
#   ./rmconfig.sh --all   # and _work: the CA, the tools, the logs
#
# Images are kept. So is the CA unless --all, so that a browser it was imported
# into trusts the next testbed too. The sysctl values config.sh raised stay.
# Only names of this testbed's are touched: the other testbeds are left alone.
set -u
source "$(dirname "$0")/env.sh"

if command -v kind >/dev/null 2>&1; then
  kind delete cluster --name "$CLUSTER" >/dev/null 2>&1
fi
# Without kind, or if it left any: the cluster's nodes by their label.
left="$(docker ps -aq --filter "label=io.x-k8s.kind.cluster=$CLUSTER")"
[[ -z "$left" ]] || docker rm -f -v $left >/dev/null 2>&1
docker rm -f "$LLB_NAME" "$DNS_NAME" >/dev/null 2>&1
host_dns_off
docker network rm "$NET" >/dev/null 2>&1
rm -f "$KUBECONFIG"
if [[ "${1:-}" == --all ]]; then
  rm -rf "$WORK"
fi
echo "testbed removed"
