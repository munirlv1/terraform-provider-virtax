Per-resource examples for the Registry and tfplugindocs.

Each resource gets examples/resources/virtax_<name>/resource.tf with the
snippet from its docs page, plus import.sh with the import id format that
page documents. Each data source gets
examples/data-sources/virtax_<name>/data-source.tf. Examples that reference
other resources assume those exist; they are not runnable stacks on their own
and must not be applied together as one directory because some reuse resource
names. The provider block they assume lives in examples/provider/provider.tf.

The full runnable stacks stay in examples/demo, examples/web-server,
examples/point-fork, examples/incident-fork, examples/migration-dry-run,
examples/pr-preview, and examples/proven-change (its agent is a deterministic
test script: no LLM, key, or network). `examples/host` is a partial example: its
host resource is commented out until the required DNS prerequisites and, for
TLS mode, certificate prerequisites are supplied.
