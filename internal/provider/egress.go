package provider

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// validateEgressConfig checks the cross-field and value constraints the API
// enforces: egress applies to net0, egress_all and egress_rules are
// alternatives, and each rule has an IPv4 block and valid ports. A value
// Terraform has not resolved yet is skipped here and checked at apply, when
// egressAtApply re-runs this check on the resolved configuration.
func validateEgressConfig(ctx context.Context, all types.Bool, rules types.List, networkID types.String, diags *diag.Diagnostics) {
	rulesConfigured := !rules.IsNull() && !rules.IsUnknown() && len(rules.Elements()) > 0
	allConfigured := !all.IsNull() && !all.IsUnknown()
	if !rules.IsNull() && !rules.IsUnknown() && len(rules.Elements()) == 0 {
		// A non-null empty list is not "no rules": the API has no empty rule
		// list to store, and Terraform will not let the provider plan null for
		// a value the configuration sets. Reject it here, at validate, with the
		// omission that does mean "no rules".
		diags.AddAttributeError(path.Root("egress_rules"), "Empty egress rules",
			"Omit egress_rules to have no rules: set egress_all = false to let nothing out, "+
				"or egress_all = true (or neither attribute) to let everything out.")
		return
	}
	if rulesConfigured && allConfigured {
		diags.AddAttributeError(path.Root("egress_all"),
			"Conflicting egress configuration",
			"Set either egress_all or egress_rules, not both: rules decide the policy when present.")
	}
	if (rulesConfigured || allConfigured) && !networkID.IsUnknown() && emptyString(networkID) {
		diags.AddAttributeError(path.Root("network_id"),
			"Egress requires a network",
			"Egress applies to net0; set network_id so the machine has a net device.")
	}
	if !rulesConfigured {
		return
	}
	if rules.IsUnknown() {
		return
	}
	for i, elem := range rules.Elements() {
		obj, ok := elem.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			continue
		}
		attrs := obj.Attributes()
		action, _ := attrs["action"].(types.String)
		to, _ := attrs["to"].(types.String)
		proto, _ := attrs["protocol"].(types.String)
		ports, _ := attrs["ports"].(types.List)
		where := path.Root("egress_rules").AtListIndex(i)
		// An action or a destination Terraform has not resolved yet (one that
		// comes from another resource) is unknown at plan: skip it here as the
		// protocol and ports checks do, and let the apply-time re-check of the
		// resolved configuration refuse a bad value. The schema requires both,
		// so a null never reaches this check.
		if !action.IsNull() && !action.IsUnknown() &&
			action.ValueString() != "allow" && action.ValueString() != "deny" {
			diags.AddAttributeError(where.AtName("action"), "Invalid egress action",
				"action must be allow or deny.")
		}
		if !to.IsNull() && !to.IsUnknown() && !validIPv4Block(to.ValueString()) {
			diags.AddAttributeError(where.AtName("to"), "Invalid egress destination",
				"to must be an IPv4 block such as 0.0.0.0/0 or 10.0.0.0/8.")
		}
		if !proto.IsNull() && !proto.IsUnknown() {
			switch proto.ValueString() {
			case "tcp", "udp", "icmp":
			default:
				diags.AddAttributeError(where.AtName("protocol"), "Invalid egress protocol",
					"protocol must be tcp, udp or icmp.")
			}
		}
		if !ports.IsNull() && !ports.IsUnknown() {
			var raw []string
			// An entry Terraform has not resolved yet (for example var.port) is
			// unknown inside an otherwise known list, and []string cannot hold
			// it: check the entries from the elements directly instead of
			// converting, skipping the ones that are still unknown.
			for _, elem := range ports.Elements() {
				s, ok := elem.(types.String)
				if !ok || s.IsNull() || s.IsUnknown() {
					continue
				}
				raw = append(raw, s.ValueString())
			}
			if len(raw) > 0 && proto.ValueString() == "icmp" {
				diags.AddAttributeError(where.AtName("ports"), "Invalid egress ports",
					"icmp has no ports.")
			}
			for _, p := range raw {
				if _, err := parsePortOrRange(p); err != nil {
					diags.AddAttributeError(where.AtName("ports"), "Invalid egress port", err.Error())
				}
			}
		}
	}
}

func validIPv4Block(s string) bool {
	ip, _, err := net.ParseCIDR(s)
	return err == nil && ip.To4() != nil
}

// egressFromModel turns the Terraform egress fields into the API's Egress.
// The API always requires a policy on update: everything=true is the default,
// and egress_all=false with no rules means nothing allowed.
func egressFromModel(ctx context.Context, all types.Bool, rules types.List, diags *diag.Diagnostics) *client.Egress {
	if all.IsUnknown() || rules.IsUnknown() {
		diags.AddError("Unresolved egress", "egress_all and egress_rules must be known before a machine RPC; no policy was sent.")
		return nil
	}
	if !rules.IsNull() && len(rules.Elements()) > 0 {
		var items []egressRuleModel
		diags.Append(rules.ElementsAs(ctx, &items, false)...)
		if diags.HasError() {
			return nil
		}
		out := &client.Egress{Rules: make([]client.EgressRule, 0, len(items))}
		for _, item := range items {
			if item.Action.IsNull() || item.Action.IsUnknown() || item.To.IsNull() || item.To.IsUnknown() ||
				item.Protocol.IsUnknown() || item.Ports.IsUnknown() {
				diags.AddError("Unresolved egress rule", "Every egress rule value must be known before a machine RPC; no policy was sent.")
				return nil
			}
			rule := client.EgressRule{
				Action:   item.Action.ValueString(),
				To:       item.To.ValueString(),
				Protocol: item.Protocol.ValueString(),
			}
			if !item.Ports.IsNull() {
				for _, elem := range item.Ports.Elements() {
					port, ok := elem.(types.String)
					if !ok || port.IsNull() || port.IsUnknown() {
						diags.AddError("Unresolved egress port", "Every egress port must be known and non-null before a machine RPC; no policy was sent.")
						return nil
					}
				}
				raw := listStrings(ctx, item.Ports, diags)
				if diags.HasError() {
					return nil
				}
				for _, p := range raw {
					port, err := parsePortOrRange(p)
					if err != nil {
						diags.AddError("Invalid egress port", err.Error())
						return nil
					}
					rule.Ports = append(rule.Ports, port)
				}
			}
			out.Rules = append(out.Rules, rule)
		}
		return out
	}
	if !all.IsNull() && !all.IsUnknown() && !all.ValueBool() {
		return &client.Egress{Everything: boolPtr(false)}
	}
	return &client.Egress{Everything: boolPtr(true)}
}

func boolPtr(v bool) *bool { return &v }

type egressRuleModel struct {
	Action   types.String `tfsdk:"action"`
	To       types.String `tfsdk:"to"`
	Protocol types.String `tfsdk:"protocol"`
	Ports    types.List   `tfsdk:"ports"`
}

func parsePortOrRange(s string) (client.PortOrRange, error) {
	if s == "" {
		return client.PortOrRange{}, fmt.Errorf("port is empty")
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		from, err := parsePort(s[:i])
		if err != nil {
			return client.PortOrRange{}, err
		}
		to, err := parsePort(s[i+1:])
		if err != nil {
			return client.PortOrRange{}, err
		}
		if to < from {
			return client.PortOrRange{}, fmt.Errorf("port span %q ends before it begins", s)
		}
		return client.PortOrRange{From: from, To: to, IsSpan: true}, nil
	}
	port, err := parsePort(s)
	if err != nil {
		return client.PortOrRange{}, err
	}
	return client.PortOrRange{Port: port}, nil
}

func parsePort(s string) (uint32, error) {
	// The canonical decimal form only: "080" parses to 80, but the state
	// would then carry the canonical "80" and every later plan would show a
	// perpetual ports diff. Refusing the non-canonical form at parse time
	// keeps the config, the state and the cluster's answer on one spelling.
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("%q is not a port in canonical form: write it without leading zeros (80, not 080)", s)
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || n == 0 || n > 65535 {
		return 0, fmt.Errorf("%q is not a port from 1 to 65535", s)
	}
	return uint32(n), nil
}

func formatPortOrRange(p client.PortOrRange) string {
	if p.IsSpan {
		return fmt.Sprintf("%d-%d", p.From, p.To)
	}
	return strconv.FormatUint(uint64(p.Port), 10)
}

func egressRulesValue(ctx context.Context, rules []client.EgressRule, prior types.List) (types.List, diag.Diagnostics) {
	if len(rules) == 0 {
		return types.ListNull(egressRuleObjectType()), nil
	}
	priorPorts := map[string]types.List{}
	if !prior.IsNull() && !prior.IsUnknown() {
		var priorRules []egressRuleModel
		if !prior.ElementsAs(ctx, &priorRules, false).HasError() {
			for _, r := range priorRules {
				priorPorts[r.Action.ValueString()+"|"+r.To.ValueString()+"|"+r.Protocol.ValueString()] = r.Ports
			}
		}
	}
	items := make([]egressRuleModel, 0, len(rules))
	for _, r := range rules {
		ports := make([]string, 0, len(r.Ports))
		for _, p := range r.Ports {
			ports = append(ports, formatPortOrRange(p))
		}
		item := egressRuleModel{
			Action:   types.StringValue(r.Action),
			To:       types.StringValue(r.To),
			Protocol: optionalString(r.Protocol),
		}
		if len(ports) == 0 {
			item.Ports = types.ListNull(types.StringType)
		} else {
			item.Ports = types.ListValueMust(types.StringType, stringValues(ports))
		}
		item.Ports = adoptEmptyList(item.Ports, priorPorts[r.Action+"|"+r.To+"|"+r.Protocol])
		items = append(items, item)
	}
	return types.ListValueFrom(ctx, egressRuleObjectType(), items)
}

func egressRuleObjectType() attr.Type {
	return types.ObjectType{AttrTypes: map[string]attr.Type{
		"action":   types.StringType,
		"to":       types.StringType,
		"protocol": types.StringType,
		"ports":    types.ListType{ElemType: types.StringType},
	}}
}

func stringValues(values []string) []attr.Value {
	out := make([]attr.Value, 0, len(values))
	for _, v := range values {
		out = append(out, types.StringValue(v))
	}
	return out
}

// egressState reflects the API's egress policy into the flat egress_all /
// egress_rules attributes. A net made or plugged without a policy gets
// everything out and the cluster reports that as Everything(true). A nil
// policy is the server's Egress::Unsaid, which an older build stored: it lets
// nothing out.
func egressState(ctx context.Context, e *client.Egress, net bool, prior types.List) (types.Bool, types.List) {
	if e == nil {
		if !net {
			// No net device: nothing to keep in, which reads as everything out.
			return types.BoolValue(true), types.ListNull(egressRuleObjectType())
		}
		return types.BoolValue(false), types.ListNull(egressRuleObjectType())
	}
	if e.Everything != nil {
		return types.BoolValue(*e.Everything), types.ListNull(egressRuleObjectType())
	}
	rules, diags := egressRulesValue(ctx, e.Rules, prior)
	if diags.HasError() {
		return types.BoolNull(), types.ListNull(egressRuleObjectType())
	}
	// Rules decide the policy, so egress_all is false whenever rules exist.
	return types.BoolValue(false), rules
}

// egressAtApply reads, for the egress attributes the plan left unknown, the
// value the configuration resolved to at apply: a configured value that is
// unknown at plan stays unknown there, so the policy the configuration names
// would otherwise be lost. The cross-field checks that could not run at plan,
// because the value was not known yet, run here on the resolved value, so an
// empty list or a value set alongside egress_all is refused instead of
// silently meaning something else. Terraform also re-validates the
// configuration at apply, once the value is known; that is what refuses a
// conditional list that resolves to empty.
func egressAtApply(ctx context.Context, plan, cfg machineModel, diags *diag.Diagnostics) machineModel {
	if !plan.EgressAll.IsUnknown() && !plan.EgressRules.IsUnknown() {
		return plan
	}
	if plan.EgressAll.IsUnknown() && !cfg.EgressAll.IsUnknown() {
		plan.EgressAll = cfg.EgressAll
	}
	if plan.EgressRules.IsUnknown() && !cfg.EgressRules.IsUnknown() {
		plan.EgressRules = cfg.EgressRules
	}
	validateEgressConfig(ctx, plan.EgressAll, plan.EgressRules, plan.NetworkID, diags)
	return plan
}

// egressChanged reports whether the planned egress leaves what the cluster
// reports now. A plan keeps an unset attribute's prior value, so it is
// compared with the API's answer (from after the machine update), not with
// the state read before it.
func egressChanged(plan machineModel, m *client.Machine) bool {
	if plan.EgressAll.IsUnknown() || plan.EgressRules.IsUnknown() {
		return false
	}
	// The plan's rules are the prior here: an explicitly empty ports list is
	// the API's no-ports answer, so an unrelated update does not call
	// SetMachineEgress for it.
	all, rules := egressState(context.Background(), m.Egress, m.NetworkID != "", plan.EgressRules)
	return !plan.EgressAll.Equal(all) || !plan.EgressRules.Equal(rules)
}
