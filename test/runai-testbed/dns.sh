#!/bin/bash
# The host's resolver and the testbed's names.
#
#   ./dns.sh          # what the host resolves now
#   ./dns.sh on       # ask rai-dns for the names under loxilb.test
#   ./dns.sh off      # stop asking it
#
# config.sh turns it on. It is the bridge's setting in systemd-resolved, so it
# goes when the network does, and a restart of systemd-resolved drops it.
set -u
source "$(dirname "$0")/env.sh"

case "${1:-status}" in
  on) host_dns_on || die "resolvectl on $NET_BRIDGE" ;;
  off) host_dns_off ;;
  status) ;;
  *) die "usage: $0 [on|off|status]" ;;
esac
resolvectl status "$NET_BRIDGE" 2>/dev/null | sed -n '/Current Scopes\|DNS Servers\|DNS Domain/p'
for name in "$DOMAIN" "probe.$DOMAIN" "probe.$INFER_DOMAIN"; do
  echo "$name -> $(getent ahostsv4 "$name" | awk 'NR==1{print $1}')"
done
host_resolves "$DOMAIN" || { echo "$DOMAIN is not $VIP"; exit 1; }
