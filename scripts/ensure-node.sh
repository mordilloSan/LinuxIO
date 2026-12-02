#!/usr/bin/env bash
# Install the pinned Node.js through nvm. The build reaches it through that
# version's own folder (mk/toolchain.mk), so nvm's default and the
# versions/node/current link, which the user's shells follow, stay the user's.
# Run as `bash -l` so the login environment is available, as the Makefile does.
# Usage: ensure-node.sh NODE_VERSION NVM_VERSION NVM_DIR
node_version="$1" nvm_version="$2" NVM_DIR="$3"
export NVM_DIR

if [ ! -d "$NVM_DIR" ]; then
	curl -o- "https://raw.githubusercontent.com/nvm-sh/nvm/v${nvm_version}/install.sh" | bash
fi

# shellcheck source=/dev/null
[ -s "$NVM_DIR/nvm.sh" ] && . "$NVM_DIR/nvm.sh" --no-use
nvm install "$node_version" >/dev/null || true
bin="$NVM_DIR/versions/node/v$node_version/bin"
if [ ! -x "$bin/node" ]; then
	echo "❌ Node.js $node_version is not installed in $NVM_DIR" >&2
	exit 1
fi
PATH="$bin:$PATH"
hash -r
echo "   Node path: $(command -v node)"
echo "   Node version: $(node -v)"
echo "   NPM version:  $(npm -v)"
echo "   NPX version:  $(npx -v)"
