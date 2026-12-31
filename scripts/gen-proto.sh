#!/bin/sh
# Generate the Go gRPC clients in internal/gen from the vendored protos
# in proto/ (Apache-2.0 edge of boxd-sh/virtax, see proto/NOTICE).
# The upstream protos carry no go_package option, so every file gets an
# explicit M mapping to the package layout internal/client expects.
#
# Clean-room: generation lands in a temp directory and only replaces
# internal/gen once every proto under proto/ is covered by the MAPS list
# and every expected package came out. A failed run leaves the committed
# generated tree untouched.
set -eu
cd "$(dirname "$0")/.."

command -v protoc >/dev/null || { echo "protoc not found"; exit 1; }
command -v protoc-gen-go >/dev/null || { echo "protoc-gen-go not found: go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6"; exit 1; }
command -v protoc-gen-go-grpc >/dev/null || { echo "protoc-gen-go-grpc not found: go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2"; exit 1; }

MOD=github.com/munirlv1/terraform-provider-virtax/internal/gen
mkdir -p internal/gen

# proto file -> generated package (path under internal/gen)
MAPS="
virtax/machine/machine.proto=$MOD/machinepb
virtax/machine/model.proto=$MOD/machinepb
virtax/cluster/cluster.proto=$MOD/clusterpb
virtax/cluster/ingress.proto=$MOD/clusterpb
virtax/cluster/access.proto=$MOD/clusterpb
virtax/cluster/changes.proto=$MOD/clusterpb
virtax/cluster/storage.proto=$MOD/clusterpb
virtax/cluster/hosted.proto=$MOD/clusterpb
virtax/cluster/nodes.proto=$MOD/clusterpb
virtax/cluster/services.proto=$MOD/clusterpb
virtax/cluster/replica.proto=$MOD/clusterpb
virtax/control/machine.proto=$MOD/control/machinepb
virtax/control/network.proto=$MOD/control/networkpb
virtax/control/disk.proto=$MOD/control/diskpb
virtax/control/host.proto=$MOD/control/hostpb
virtax/control/point.proto=$MOD/control/pointpb
virtax/control/port.proto=$MOD/control/portpb
virtax/control/cluster.proto=$MOD/control/clusterpb
virtax/control/access.proto=$MOD/control/accesspb
virtax/control/secret.proto=$MOD/control/secretpb
virtax/control/registry.proto=$MOD/control/registrypb
virtax/control/gateway.proto=$MOD/control/gatewaypb
virtax/control/inside.proto=$MOD/control/insidepb
virtax/control/range.proto=$MOD/control/rangepb
"

GO_OPTS="paths=source_relative"
GRPC_OPTS="paths=source_relative"
FILES=""
for pair in $MAPS; do
  file=${pair%%=*}
  pkg=${pair#*=}
  GO_OPTS="$GO_OPTS,M$file=$pkg"
  GRPC_OPTS="$GRPC_OPTS,M$file=$pkg"
  FILES="$FILES proto/$file"
done

# Every vendored proto must be mapped: a file missing from MAPS would be
# silently left ungenerated, and the drift check in CI would never see it.
for proto in $(find proto -name '*.proto' | sort); do
  rel=${proto#proto/}
  case "$MAPS" in
    *"$rel="*) ;;
    *) echo "proto/$rel is not in MAPS: add it (or remove the file) and regenerate" >&2; exit 1 ;;
  esac
done

# shellcheck disable=SC2086
# Include the well-known types (google/protobuf/*.proto). A protoc from a
# release zip keeps them in ../include beside the binary; a system package puts
# them under /usr/include. Set PROTOC_INCLUDE to override.
INCLUDE=${PROTOC_INCLUDE:-}
if [ -z "$INCLUDE" ]; then
  for cand in "$(dirname "$(command -v protoc)")/../include" /usr/include /usr/local/include; do
    if [ -f "$cand/google/protobuf/timestamp.proto" ]; then INCLUDE=$cand; break; fi
  done
fi
[ -n "$INCLUDE" ] || { echo "google/protobuf/*.proto not found; set PROTOC_INCLUDE"; exit 1; }

# Clean-room generation: build into a temp tree first and only swap it in
# when every mapped file came out. A protoc failure or an incomplete
# toolchain then leaves the committed generated code untouched, instead of
# half-replacing it.
WORK=$(mktemp -d)
mkdir -p "$WORK/gen"
trap 'rm -rf "$WORK"' EXIT

# $FILES must word-split into one argument per proto.
# shellcheck disable=SC2086
protoc -I proto -I "$INCLUDE" \
  --go_out="$WORK/gen" --go_opt="$GO_OPTS" \
  --go-grpc_out="$WORK/gen" --go-grpc_opt="$GRPC_OPTS" \
  $FILES

# paths=source_relative writes virtax/...; flatten to the package layout
# above.
mkdir -p "$WORK/flat/machinepb" "$WORK/flat/clusterpb" \
  "$WORK/flat/control/machinepb" "$WORK/flat/control/networkpb" \
  "$WORK/flat/control/diskpb" "$WORK/flat/control/hostpb" \
  "$WORK/flat/control/pointpb" "$WORK/flat/control/portpb" "$WORK/flat/control/clusterpb" \
  "$WORK/flat/control/accesspb" "$WORK/flat/control/secretpb" "$WORK/flat/control/registrypb" \
  "$WORK/flat/control/gatewaypb" "$WORK/flat/control/insidepb" "$WORK/flat/control/rangepb"
mv "$WORK/gen/virtax/machine/"*.go "$WORK/flat/machinepb/"
mv "$WORK/gen/virtax/cluster/"*.go "$WORK/flat/clusterpb/"
for svc in machine network disk host point port cluster access secret registry gateway inside range; do
  mv "$WORK/gen/virtax/control/$svc.pb.go" "$WORK/flat/control/${svc}pb/"
  if [ -f "$WORK/gen/virtax/control/${svc}_grpc.pb.go" ]; then
    mv "$WORK/gen/virtax/control/${svc}_grpc.pb.go" "$WORK/flat/control/${svc}pb/"
  fi
done

# Every mapped package must hold generated code: a mapping to a mistyped
# package name fails here, before anything is replaced.
for pair in $MAPS; do
  pkg=${pair#*=}
  dir=internal/gen${pkg#"$MOD"}
  case "$dir" in
    */control/*) dir="$WORK/flat/control/${dir##*/control/}" ;;
    *) dir="$WORK/flat/${dir##internal/gen/}" ;;
  esac
  ls "$dir"/*.pb.go >/dev/null 2>&1 || { echo "no generated file in $pkg: check the MAPS entry" >&2; exit 1; }
done

# The swap is total: generated files the protos no longer produce cannot
# survive a regeneration as stale leftovers.
rm -rf internal/gen/machinepb internal/gen/clusterpb internal/gen/control
cp -R "$WORK/flat/machinepb" "$WORK/flat/clusterpb" internal/gen/
mkdir -p internal/gen/control
cp -R "$WORK/flat/control/." internal/gen/control/
rm -rf "$WORK/gen" "$WORK/flat"
echo "generated internal/gen"
