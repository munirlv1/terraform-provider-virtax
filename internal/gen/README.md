# internal/gen

Generated Go protobuf/gRPC clients. This directory **is committed**: the
provider builds from a fresh clone without any proto toolchain installed.

Run `./scripts/gen-proto.sh` only after changing a file under `proto/` — it
regenerates every file here from the vendored protos (needs `protoc`,
`protoc-gen-go` and `protoc-gen-go-grpc`; versions are in the script's error
message and the main README's Development section).
