#!/usr/bin/env bash
# Refresh the vendored Calico Goldmane API in internal/traffic/goldmanepb from a
# Calico release tag. Copies goldmane/proto/api.proto and its generated Go code
# as Calico ships them, renames the Go package to goldmanepb and adds the
# Apache-2.0 header Calico's sources carry.
#
# Usage: scripts/update-goldmane-proto.sh [tag]   (default: v3.30.4)
#
# Needs git and network access to github.com/projectcalico/calico.
set -euo pipefail

TAG="${1:-v3.30.4}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DEST="$ROOT/internal/traffic/goldmanepb"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK:?}"' EXIT

git clone --quiet --depth 1 --branch "$TAG" --filter=blob:none --sparse \
  https://github.com/projectcalico/calico.git "$WORK/calico"
git -C "$WORK/calico" sparse-checkout set goldmane/proto

HEADER='// Copyright (c) 2025 Tigera, Inc. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
'

for f in api.proto api.pb.go api_grpc.pb.go; do
  src="$WORK/calico/goldmane/proto/$f"
  {
    printf '%s\n' "$HEADER"
    sed 's/^package proto$/package goldmanepb/' "$src"
  } > "$DEST/$f"
done

echo "Updated $DEST from Calico $TAG"
