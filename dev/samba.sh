#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
# Bring the Samba of the integration tests up, or take it down. The container
# has one share, personal_folder, that the user alice may write in, and it
# listens on 127.0.0.1:1445.
#
# The container is made new every time, so that the share is empty and the
# tests do not find the files of an earlier run. Only a container that
# carries the label of this script is removed, so that no other container is
# ever touched.
set -eu

name=sudr-samba
image=localhost/sudr-samba
label=sudr.samba
root=$(cd "$(dirname "$0")/.." && pwd)

# ours says whether the container is one of this script's.
ours() {
    [ "$(podman inspect -f "{{index .Config.Labels \"$label\"}}" "$name" 2>/dev/null || true)" = yes ]
}

case "${1:-}" in
up)
    if ours; then
        podman rm -f "$name" >/dev/null 2>&1 || true
    fi
    podman build -q -t "$image" "$root/dev/samba" >/dev/null
    podman run -d --name "$name" --label "$label=yes" -p 127.0.0.1:1445:445 "$image" >/dev/null
    i=0
    until podman exec "$name" /bin/bash -c 'exec 3<>/dev/tcp/127.0.0.1/445' 2>/dev/null; do
        i=$((i + 1))
        if [ "$i" -gt 60 ] || [ "$(podman inspect -f '{{.State.Running}}' "$name")" != true ]; then
            podman logs "$name" >&2
            echo "$name did not become ready" >&2
            exit 1
        fi
        sleep 0.5
    done
    echo "$name is ready"
    ;;
down)
    if ours; then
        podman rm -f "$name" >/dev/null 2>&1 || true
    fi
    ;;
*)
    echo "usage: $0 up|down" >&2
    exit 2
    ;;
esac
