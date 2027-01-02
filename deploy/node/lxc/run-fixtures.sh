#!/bin/sh
# Run the offline fixture qualification suite (no host, no network, no root).
set -eu
DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PYTHON=$(command -v python3 || command -v python)
cd "$DIR/../../.."
exec "$PYTHON" -m unittest -v deploy.node.lxc.tests.test_node_lxc
