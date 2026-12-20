#!/usr/bin/env bash
# Install / upgrade the Advanced Time Server server from this git checkout.
#   sudo ./install.sh        (more: sudo ./install.sh --help)
exec "$(dirname "$(readlink -f "$0")")/deploy/install-server.sh" "$@"
