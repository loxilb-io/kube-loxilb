#!/bin/bash
# A backend for one connection (socat runs it for each) that says what it was
# asked: the request line, the headers a proxy adds, and how many body bytes
# came with a Content-Length. An upgrade request gets 101 and its bytes back.
IFS= read -r req
req="${req%$'\r'}"
cl=0 up="" hdrs=""
while IFS= read -r line; do
  line="${line%$'\r'}"
  [[ -z "$line" ]] && break
  low="${line,,}"
  case "$low" in content-length:*) cl="${line#*: }" ;; upgrade:*) up=1 ;; esac
  case "$low" in host:* | x-forwarded-* | forwarded:*) hdrs+="$line"$'\n' ;; esac
done
if [[ -n "$up" ]]; then
  printf 'HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nX-Served-By: %s\r\n\r\n' "$SVC"
  exec cat
fi
got=0
((cl > 0)) && got=$(head -c "$cl" | wc -c)
body="svc=$SVC"$'\n'"request=$req"$'\n'"body-bytes=$got"$'\n'"$hdrs"
printf 'HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s' "${#body}" "$body"
