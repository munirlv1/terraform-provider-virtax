# Per-resource examples for the Registry and tfplugindocs.
#
# Each resource gets examples/resources/virtax_<name>/resource.tf with the
# snippet from its docs page, plus import.sh with the import id format that
# page documents. Each data source gets
# examples/data-sources/virtax_<name>/data-source.tf. Examples that reference
# other resources assume those exist (apply examples/demo first, or apply the
# whole directory); they are not runnable stacks on their own. The provider
# block they assume lives in examples/provider/provider.tf.
#
# The full runnable stacks stay in examples/demo, examples/web-server,
# examples/point-fork, and examples/host.
