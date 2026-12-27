#!/bin/sh
# Generate the Go gRPC clients in internal/gen from the vendored protos
# in proto/ (Apache-2.0 edge of boxd-sh/virtax, see proto/NOTICE).
# The upstream protos carry no go_package option, so every file gets an
# explicit M mapping to the package layout internal/client expects.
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

protoc -I proto -I "$INCLUDE" \
  --go_out=internal/gen --go_opt="$GO_OPTS" \
  --go-grpc_out=internal/gen --go-grpc_opt="$GRPC_OPTS" \
  $FILES

# paths=source_relative writes internal/gen/virtax/...; flatten to the
# package layout above.
mkdir -p internal/gen/machinepb internal/gen/clusterpb \
  internal/gen/control/machinepb internal/gen/control/networkpb \
  internal/gen/control/diskpb internal/gen/control/hostpb \
  internal/gen/control/pointpb internal/gen/control/portpb internal/gen/control/clusterpb \
  internal/gen/control/accesspb internal/gen/control/secretpb internal/gen/control/registrypb \
  internal/gen/control/gatewaypb internal/gen/control/insidepb internal/gen/control/rangepb
mv internal/gen/virtax/machine/*.go internal/gen/machinepb/
mv internal/gen/virtax/cluster/*.go internal/gen/clusterpb/
for svc in machine network disk host point port cluster access secret registry gateway inside range; do
  mv "internal/gen/virtax/control/$svc.pb.go" "internal/gen/control/${svc}pb/"
  if [ -f "internal/gen/virtax/control/${svc}_grpc.pb.go" ]; then
    mv "internal/gen/virtax/control/${svc}_grpc.pb.go" "internal/gen/control/${svc}pb/"
  fi
done
rm -rf internal/gen/virtax
echo "generated internal/gen"
