package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func TestMachineCreateRejectsUnresolvedNestedValuesBeforeRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		mutate func(*machineModel)
	}{
		{name: "unknown command element", mutate: func(p *machineModel) {
			p.Command = types.ListValueMust(types.StringType, []attr.Value{types.StringUnknown()})
		}},
		{name: "null args element", mutate: func(p *machineModel) {
			p.Args = types.ListValueMust(types.StringType, []attr.Value{types.StringNull()})
		}},
		{name: "unknown environment value", mutate: func(p *machineModel) {
			p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringUnknown()})
		}},
		{name: "null secret reference", mutate: func(p *machineModel) {
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringNull()})
		}},
		{name: "unknown env_from store", mutate: func(p *machineModel) {
			p.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{types.StringUnknown()})
		}},
		{name: "unknown secret file", mutate: func(p *machineModel) {
			p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{types.ObjectUnknown(secretFileObjectType().(types.ObjectType).AttrTypes)})
		}},
		{name: "unknown secret file attribute", mutate: func(p *machineModel) {
			p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/run/secret"), "secret": types.StringUnknown(),
				"mode": types.StringNull(), "user": types.StringNull(),
			})})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
			tt.mutate(&plan)
			stub := &createReviewClient{reviewCallClient: reviewCallClient{t: t}}
			_, resp, stateSet := runMachineCreate(t, stub, plan)
			if !resp.Diagnostics.HasError() {
				t.Fatal("Create succeeded, want unresolved-value diagnostic")
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after unresolved create: %v", stub.calls)
			}
			if stateSet {
				t.Fatal("rejected create wrote state")
			}
		})
	}
}

func TestMachineUpdateRejectsUnresolvedValuesBeforeRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		mutate func(*machineModel)
		want   string
	}{
		{name: "unknown size", mutate: func(p *machineModel) { p.CPUs = types.Int64Unknown() }, want: "Unresolved update value"},
		{name: "unknown egress", mutate: func(p *machineModel) { p.EgressAll = types.BoolUnknown() }, want: "Unresolved update value"},
		{name: "unknown environment value", mutate: func(p *machineModel) {
			p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringUnknown()})
		}, want: "Unresolved environment variable"},
		{name: "null command element", mutate: func(p *machineModel) {
			p.Command = types.ListValueMust(types.StringType, []attr.Value{types.StringNull()})
		}, want: "Unresolved list value"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prior, plan := machineUpdateModels(ctx, "running")
			tt.mutate(&plan)
			stub := &machineUpdateClient{}
			got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), tt.want) {
				t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tt.want)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after unresolved update: %v", stub.calls)
			}
			if got.Name.ValueString() != prior.Name.ValueString() {
				t.Fatalf("state name = %q, want prior %q", got.Name.ValueString(), prior.Name.ValueString())
			}
		})
	}
}
