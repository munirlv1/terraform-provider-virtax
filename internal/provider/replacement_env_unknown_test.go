package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An unknown env_secret element on a replacement's plan is not "no
// environment": the configuration names a secret, Terraform just has not
// resolved the reference yet (it resolves on the apply's own plan, where
// Create refuses a value still unknown). validateReplacementPlanEnv must
// count it as configured the way it counts an unknown env literal — a
// placeholder entry — so the environment checks that read KNOWN values keep
// failing the plan early: an EFI replacement whose only environment value is
// an unknown env_secret element is refused at plan, while the replaced
// machine still stands, instead of surviving the plan and failing at apply
// after the replace destroy already removed it. The same placeholder covers
// an unknown env_from store and an unknown secret_files element.
func TestMachineReplacementEFIRefusedWithOnlyUnknownEnvSecret(t *testing.T) {
	resp, _ := modifyPlanReplacement(t, nil,
		func(p *machineModel) {
			p.DiskID = types.StringValue("dsk_2") // replacement trigger
			p.Kind = types.StringValue("efi")
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringUnknown(), // e.g. "${new_store.id}/TOKEN"
			})
		},
		nil,
		func(c *machineModel) {
			c.Kind = types.StringValue("efi")
			c.Env = types.MapNull(types.StringType)
			c.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringUnknown(),
			})
			c.EnvFrom = types.ListNull(types.StringType)
			c.SecretFiles = types.ListNull(secretFileObjectType())
		})
	if !resp.Diagnostics.HasError() {
		t.Fatal("efi replacement whose only environment value is an unknown env_secret element planned cleanly; want the Unsupported on an EFI create refusal at plan")
	}
	found := false
	for _, d := range resp.Diagnostics.Errors() {
		if strings.Contains(d.Summary(), "Unsupported on an EFI create") {
			found = true
		}
	}
	if !found {
		t.Fatalf("diagnostics = %v, want \"Unsupported on an EFI create\"", resp.Diagnostics)
	}
}

// The same placeholder covers the other two collections: an efi replacement
// configured with only an unknown env_from store, or only an unknown
// secret_files element, is refused at plan like the env_secret one.
func TestMachineReplacementEFIRefusedWithOnlyUnknownEnvFromOrSecretFile(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*machineModel)
	}{
		{"env_from", func(p *machineModel) {
			p.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{
				types.StringUnknown(), // e.g. the id of a store made in this apply
			})
		}},
		{"secret_files", func(p *machineModel) {
			p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
				types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
					"path":   types.StringValue("/run/secrets/k"),
					"secret": types.StringUnknown(),
					"mode":   types.StringNull(),
					"user":   types.StringNull(),
				}),
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := modifyPlanReplacement(t, nil,
				func(p *machineModel) {
					p.DiskID = types.StringValue("dsk_2") // replacement trigger
					p.Kind = types.StringValue("efi")
					tc.mutate(p)
				},
				nil,
				func(c *machineModel) {
					c.Kind = types.StringValue("efi")
					c.Env = types.MapNull(types.StringType)
					c.EnvSecret = types.MapNull(types.StringType)
					c.EnvFrom = types.ListNull(types.StringType)
					c.SecretFiles = types.ListNull(secretFileObjectType())
					tc.mutate(c)
				})
			if !resp.Diagnostics.HasError() {
				t.Fatalf("efi replacement with only an unknown %s element planned cleanly; want the EFI refusal at plan", tc.name)
			}
			found := false
			for _, d := range resp.Diagnostics.Errors() {
				if strings.Contains(d.Summary(), "Unsupported on an EFI create") {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics = %v, want \"Unsupported on an EFI create\"", resp.Diagnostics)
			}
		})
	}
}

// The carve-out stands behind the refusal: an OCI replacement with the same
// unknown env_secret element still plans cleanly (Create refuses a
// still-unknown element on the apply's own plan, before any RPC).
func TestMachineReplacementOCIStillPlansWithUnknownEnvSecret(t *testing.T) {
	resp, _ := modifyPlanReplacement(t, nil,
		func(p *machineModel) {
			p.DiskID = types.StringValue("dsk_2") // replacement trigger
			p.Kind = types.StringValue("oci")
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringUnknown(),
			})
		},
		nil,
		func(c *machineModel) {
			c.Kind = types.StringValue("oci")
			c.Env = types.MapNull(types.StringType)
			c.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringUnknown(),
			})
			c.EnvFrom = types.ListNull(types.StringType)
			c.SecretFiles = types.ListNull(secretFileObjectType())
		})
	if resp.Diagnostics.HasError() {
		t.Fatalf("oci replacement with an unknown env_secret element errored; the element resolves at apply: %v", resp.Diagnostics)
	}
}
