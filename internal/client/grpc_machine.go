package client

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// phaseName maps the machine phase enum. A value the protos do not define
// (a newer cluster) is the unknownEnum sentinel, never a guess: a phase the
// provider cannot name must not read as stopped, or an update would stop or
// start a machine over it.
func phaseName(p machinepb.Phase) string {
	switch p {
	case machinepb.Phase_PHASE_STOPPED:
		return "stopped"
	case machinepb.Phase_PHASE_RUNNING:
		return "running"
	case machinepb.Phase_PHASE_PAUSED:
		return "paused"
	case machinepb.Phase_PHASE_HIBERNATED:
		return "hibernated"
	default:
		return unknownEnum(int32(p))
	}
}

// kindName maps the boot kind. Unknown to the protos means the sentinel, so
// a newer cluster's kind never reads as oci.
func kindName(k machinepb.Kind) string {
	switch k {
	case machinepb.Kind_KIND_OCI:
		return "oci"
	case machinepb.Kind_KIND_EFI:
		return "efi"
	default:
		return unknownEnum(int32(k))
	}
}

// architectureName maps the disk architecture. An unset architecture is "" —
// a disk made empty or from a URL, or before rules 8 — and stays ""; a value
// the protos do not define is the sentinel, never a guess of x86_64.
func architectureName(a *machinepb.Architecture) string {
	if a == nil {
		return ""
	}
	switch *a {
	case machinepb.Architecture_ARCHITECTURE_X86_64:
		return "x86_64"
	case machinepb.Architecture_ARCHITECTURE_ARM64:
		return "arm64"
	default:
		return unknownEnum(int32(*a))
	}
}

// toMachine maps a placed machine. It fails closed: a phase the protos do
// not define, or an egress policy it cannot fully read (an unknown action,
// protocol or oneof variant), is an error — not a guess of stopped or allow
// that a phase move could act on or an update could overwrite. An unknown
// kind maps to the sentinel: nothing acts on kind without first comparing it
// to a known value, which refuses.
func toMachine(p *clusterpb.Placed) (*Machine, error) {
	phase, wanted := phaseName(p.GetPhase()), phaseName(p.GetWanted())
	if IsUnknownEnum(phase) || IsUnknownEnum(wanted) {
		return nil, fmt.Errorf("machine %s: phase %s or wanted %s is not one this provider knows; upgrade the provider to read it",
			p.GetId(), phase, wanted)
	}
	m := &Machine{
		ID: p.GetId(), Name: p.GetName(), Labels: p.GetLabels(), Tags: p.GetTags(),
		Phase: phase, WantedPhase: wanted,
		On: p.GetOn(), FromPoint: p.GetFrom(), Waiting: p.GetWaiting(),
	}
	inside, err := insideFromProto(p.GetInside())
	if err != nil {
		return nil, fmt.Errorf("machine %s: %w", p.GetId(), err)
	}
	m.Inside = inside
	if shape := p.GetShape(); shape != nil {
		m.CPUs = shape.GetCpus()
		m.MemoryBytes = shape.GetMemory()
		if most := shape.GetMost(); most != nil {
			m.MaxCPUs = most.GetCpus()
			m.MaxMemory = most.GetMemory()
		}
		m.Kind = kindName(shape.GetKind())
		var extraBlocks, extraNets []string
		for _, dev := range shape.GetDevices() {
			if block := dev.GetBlock(); block != nil {
				if m.BootDiskID == "" || block.GetName() == "boot" {
					m.BootDiskID = block.GetDisk()
					continue
				}
				// A block device besides the boot disk: this provider has no
				// resource for it, so its name travels back for readers to
				// warn about instead of silently ignoring it.
				extraBlocks = append(extraBlocks, block.GetName())
			}
		}
		// Network, egress and address all come from the machine's MAIN net
		// device, and its name travels back on the Machine so an egress
		// update targets the device this read modeled. The main device is
		// the one NAMED net0 — the name this provider's create gives — not
		// merely the first in iteration order: a machine whose device order
		// disagrees with its names would otherwise be read from one device
		// and written to another. A machine without a net0 keeps the first
		// net device, the shape older reads modeled; every other net device
		// is extra, warned about by readers.
		main := -1
		for i, dev := range shape.GetDevices() {
			if net := dev.GetNet(); net != nil && net.GetName() == "net0" {
				main = i
				break
			}
		}
		for i, dev := range shape.GetDevices() {
			net := dev.GetNet()
			if net == nil {
				continue
			}
			if i == main || (main < 0 && m.NetworkID == "" && m.Egress == nil && m.NetAddress == "") {
				m.NetName = net.GetName()
				m.NetworkID = net.GetNetwork()
				egress, err := egressFromProto(net.GetEgress(), net.GetName())
				if err != nil {
					return nil, err
				}
				m.Egress = egress
				m.NetAddress = net.GetAddress()
				continue
			}
			extraNets = append(extraNets, net.GetName())
		}
		m.ExtraBlocks, m.ExtraNets = extraBlocks, extraNets
	}
	return m, nil
}

// insideFromProto reads back what the cluster says the machine runs. A nil
// Inside (an efi machine) answers nil. An env value or secret-file variant
// the protos do not define is an error, not a skipped entry: a read that
// dropped one would plan an update that overwrites the machine's real
// environment.
func insideFromProto(in *machinepb.Inside) (*Inside, error) {
	if in == nil {
		return nil, nil
	}
	out := &Inside{EnvFrom: in.GetEnvironment().GetEnvFrom()}
	if run := in.GetRun(); run != nil {
		out.Command, out.Args = run.GetCommand(), run.GetArgs()
	}
	if env := in.GetEnvironment().GetEnv(); len(env) > 0 {
		out.Env = make(map[string]EnvValue, len(env))
		for k, v := range env {
			switch val := v.GetEnvValue().(type) {
			case *machinepb.EnvValue_Value:
				out.Env[k] = EnvValue{Value: val.Value}
			case *machinepb.EnvValue_Secret:
				out.Env[k] = EnvValue{Secret: &SecretRef{Store: val.Secret.GetStore(), Name: val.Secret.GetName()}}
			default:
				return nil, fmt.Errorf("environment variable %s is of a kind this provider does not know; upgrade the provider to read it", k)
			}
		}
	}
	for _, f := range in.GetEnvironment().GetFiles() {
		file := SecretFile{
			Path:   f.GetPath(),
			Secret: SecretRef{Store: f.GetSecret().GetStore(), Name: f.GetSecret().GetName()},
			User:   f.GetUser(),
		}
		if f.Mode != nil {
			file.Mode = "0" + strconv.FormatUint(uint64(f.GetMode()), 8)
		}
		out.Files = append(out.Files, file)
	}
	return out, nil
}

// egressFromProto maps the cluster's egress policy. It is fail-closed at
// every layer:
//
//   - a oneof variant the protos do not define (a newer cluster) is an
//     error. It is told apart from the server's legacy Egress::Unsaid — both
//     leave the oneof unset — by the unknown fields a future variant leaves
//     behind. Unsaid maps to nil, which egressState reads as "nothing out";
//     a future variant must error instead, or the policy would read as
//     deny-all that an update could overwrite.
//   - an unknown action is not allow (the default the old code guessed), and
//     an unknown protocol is not tcp.
//   - an unreadable rule skips nothing: the whole policy fails so the rules
//     list never shows fewer rules than the cluster holds.
//
// name is the net device's name, for the error message only.
func egressFromProto(e *machinepb.Egress, name string) (*Egress, error) {
	if e == nil {
		return nil, nil
	}
	switch kind := e.GetEgress().(type) {
	case *machinepb.Egress_Everything:
		everything := kind.Everything
		return &Egress{Everything: &everything}, nil
	case *machinepb.Egress_Rules:
		out := &Egress{Rules: make([]EgressRule, 0, len(kind.Rules.GetRules()))}
		for i, r := range kind.Rules.GetRules() {
			rule := EgressRule{To: r.GetTo()}
			switch r.GetAction() {
			case machinepb.Rule_ACTION_ALLOW:
				rule.Action = "allow"
			case machinepb.Rule_ACTION_DENY:
				rule.Action = "deny"
			default:
				return nil, fmt.Errorf("net device %s: egress rule %d has unknown action %d; upgrade the provider to read it", name, i, r.GetAction())
			}
			if r.Protocol != nil {
				switch r.GetProtocol() {
				case machinepb.Rule_PROTOCOL_TCP:
					rule.Protocol = "tcp"
				case machinepb.Rule_PROTOCOL_UDP:
					rule.Protocol = "udp"
				case machinepb.Rule_PROTOCOL_ICMP:
					rule.Protocol = "icmp"
				default:
					return nil, fmt.Errorf("net device %s: egress rule %d has unknown protocol %d; upgrade the provider to read it", name, i, r.GetProtocol())
				}
			}
			for _, pr := range r.GetPorts() {
				switch p := pr.GetPortOrRange().(type) {
				case *machinepb.PortOrRange_Port:
					rule.Ports = append(rule.Ports, PortOrRange{Port: p.Port})
				case *machinepb.PortOrRange_Ports:
					rule.Ports = append(rule.Ports, PortOrRange{From: p.Ports.GetFrom(), To: p.Ports.GetTo(), IsSpan: true})
				default:
					// A port entry whose oneof this build does not name —
					// the legacy unset oneof carries no bytes, a future
					// variant's wire bytes stay behind as unknown fields —
					// must not drop out of the list: the mapped rules would
					// show fewer ports than the cluster holds and an update
					// would overwrite the policy without them.
					return nil, fmt.Errorf("net device %s: egress rule %d has a port entry of a kind this provider does not know; upgrade the provider to read it", name, i)
				}
			}
			out.Rules = append(out.Rules, rule)
		}
		return out, nil
	default:
		// A future oneof variant carries its wire bytes in unknown fields;
		// the legacy Unsaid stores nothing at all.
		if len(e.ProtoReflect().GetUnknown()) > 0 {
			return nil, fmt.Errorf("net device %s: egress policy is of a kind this provider does not know; upgrade the provider to read it", name)
		}
		return nil, nil
	}
}

func egressToProto(e *Egress) (*machinepb.Egress, error) {
	if e == nil {
		return nil, nil
	}
	if e.Everything != nil {
		return &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: *e.Everything}}, nil
	}
	rules := &machinepb.Rules{Rules: make([]*machinepb.Rule, 0, len(e.Rules))}
	for i, r := range e.Rules {
		rule := &machinepb.Rule{To: r.To}
		switch r.Action {
		case "deny":
			rule.Action = machinepb.Rule_ACTION_DENY
		case "allow":
			rule.Action = machinepb.Rule_ACTION_ALLOW
		default:
			// Anything else would send a rule the cluster reads as ALLOW
			// (the proto's zero) — the opposite of what was asked.
			return nil, fmt.Errorf("egress rule %d has unknown action %q; want allow or deny", i, r.Action)
		}
		switch r.Protocol {
		case "":
			// No protocol: the rule matches every protocol.
		case "tcp":
			proto := machinepb.Rule_PROTOCOL_TCP
			rule.Protocol = &proto
		case "udp":
			proto := machinepb.Rule_PROTOCOL_UDP
			rule.Protocol = &proto
		case "icmp":
			proto := machinepb.Rule_PROTOCOL_ICMP
			rule.Protocol = &proto
		default:
			return nil, fmt.Errorf("egress rule %d has unknown protocol %q; want tcp, udp, icmp, or none for every protocol", i, r.Protocol)
		}
		for _, pr := range r.Ports {
			switch {
			case pr.IsSpan:
				rule.Ports = append(rule.Ports, &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Ports{
					Ports: &machinepb.PortRange{From: pr.From, To: pr.To},
				}})
			case pr.Port != 0:
				rule.Ports = append(rule.Ports, &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Port{Port: pr.Port}})
			default:
				return nil, fmt.Errorf("egress rule %d has a port entry that names no port; want a port, or a from-to span", i)
			}
		}
		rules.Rules = append(rules.Rules, rule)
	}
	return &machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: rules}}, nil
}

// sizeWithMost builds the machine size, setting the grow ceiling (most) when
// the spec gives one, so the machine can later be resized up to it.
func sizeWithMost(spec MachineSpec) *machinepb.Size {
	size := &machinepb.Size{Cpus: spec.CPUs, Memory: spec.MemoryBytes}
	if spec.MaxCPUs > spec.CPUs || spec.MaxMemory > spec.MemoryBytes {
		most := &machinepb.MostGiven{}
		if spec.MaxCPUs > spec.CPUs {
			most.Cpus = &spec.MaxCPUs
		}
		if spec.MaxMemory > spec.MemoryBytes {
			most.Memory = &spec.MaxMemory
		}
		size.Most = most
	}
	return size
}

func (c *grpcClient) CreateMachine(ctx context.Context, spec MachineSpec, waitRunning bool) (*Machine, error) {
	if spec.MaxCPUs != 0 && spec.MaxCPUs < spec.CPUs {
		return nil, fmt.Errorf("create machine: max_cpus is smaller than cpus")
	}
	if spec.MaxMemory != 0 && spec.MaxMemory < spec.MemoryBytes {
		return nil, fmt.Errorf("create machine: max_memory_bytes is smaller than memory_bytes")
	}
	start := &machinepb.Start{}
	switch {
	case spec.Start.PointID != "":
		// FromPoint inherits the point's size and has no size field. Refuse
		// ceilings rather than silently recording maxima that were not sent.
		if spec.MaxCPUs != 0 || spec.MaxMemory != 0 {
			return nil, fmt.Errorf("create machine: max_cpus and max_memory_bytes are not supported for a point fork")
		}
		start.From = &machinepb.Start_Point{Point: &machinepb.FromPoint{
			Point: spec.Start.PointID, Disk: spec.Start.DiskID,
		}}
	case spec.Start.EFI:
		start.From = &machinepb.Start_Efi{Efi: &machinepb.FromEfi{
			Disk: spec.Start.DiskID,
			Size: sizeWithMost(spec),
		}}
	case spec.Start.DiskID != "":
		oci := &machinepb.FromOci{
			Disk: spec.Start.DiskID,
			Size: sizeWithMost(spec),
		}
		inside := &machinepb.Inside{}
		if len(spec.Command) > 0 || len(spec.Args) > 0 {
			inside.Run = &machinepb.Run{Command: spec.Command, Args: spec.Args}
		}
		if spec.Environment != nil {
			// The full environment (literal and secret variables, store-wide
			// variables, secret files) goes in the direct OCI create request.
			envProto, err := spec.Environment.toProto()
			if err != nil {
				return nil, fmt.Errorf("create machine: %w", err)
			}
			inside.Environment = envProto
		} else if len(spec.Env) > 0 {
			env := make(map[string]*machinepb.EnvValue, len(spec.Env))
			for k, v := range spec.Env {
				env[k] = &machinepb.EnvValue{EnvValue: &machinepb.EnvValue_Value{Value: v}}
			}
			inside.Environment = &machinepb.Environment{Env: env}
		}
		if inside.Run != nil || inside.Environment != nil {
			oci.Inside = inside
		}
		start.From = &machinepb.Start_Oci{Oci: oci}
	default:
		return nil, fmt.Errorf("create machine: disk_id or point_id is required")
	}

	req := &machinectlpb.CreateRequest{Start: start, Described: described(spec.Described)}
	if spec.On != "" {
		req.On = &spec.On
	}
	if spec.NetworkID != "" {
		egress, err := egressToProto(spec.Egress)
		if err != nil {
			return nil, fmt.Errorf("create machine: %w", err)
		}
		req.Devices = []*machinepb.Device{{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name:    "net0",
			Network: spec.NetworkID,
			Egress:  egress,
		}}}}
	}
	if !waitRunning {
		placed, err := c.machines.Create(ctx, req)
		if err != nil {
			return nil, wrap("create machine", err)
		}
		m, terr := toMachine(placed)
		if terr != nil {
			return m, fmt.Errorf("create machine: %w", terr)
		}
		return m, nil
	}
	// One timeout covers follower startup, Create and the wait, so a stalled
	// stream header or Create answer cannot outlive the configured wait.
	opCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	// The ID is unknown until Create answers, so follow every machine until
	// then and select the created one in the wait. The stream must have
	// started before Create, or its call-off could precede the subscription.
	follower, err := c.openMachineEvents(opCtx, "")
	if err == nil {
		defer follower.close()
	} else {
		// Event delivery is an optimization; polling remains available when the
		// event service cannot start.
		follower = nil
	}
	placed, err := c.machines.Create(opCtx, req)
	if err != nil {
		return nil, wrap("create machine", err)
	}
	// Keep the created machine on a translation error so the provider can
	// still record its ID in state and destroy can clean it up.
	m, terr := toMachine(placed)
	if terr != nil {
		return m, fmt.Errorf("create machine: %w", terr)
	}
	asked := clusterpb.Doing_DOING_START
	// Keep the created machine when the wait fails, so the provider can
	// still record its ID in state and destroy can clean it up.
	waited, err := c.waitFollowedPhase(opCtx, ctx, follower, m.ID, "running", &asked, nil)
	if waited != nil {
		m = waited
	}
	return m, err
}

// waitPhase waits for a phase without asking for an operation of its own.
func (c *grpcClient) waitPhase(ctx context.Context, id, phase string) (*Machine, error) {
	opCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	follower, err := c.openMachineEvents(opCtx, id)
	if err == nil {
		defer follower.close()
	} else {
		follower = nil
	}
	return c.waitFollowedPhase(opCtx, ctx, follower, id, phase, nil, nil)
}

// waitFollowedPhase waits on an event stream that started before the initial
// Get or operation. asked is the operation whose call-off ends this wait; nil
// leaves a phase-only wait to its events, since it has no operation to match.
// baseline is the pre-mutation call-off record for operations, such as Wake,
// whose accepted RPC does not clear an earlier record. parent distinguishes
// caller cancellation/deadlines from expiration of this operation's own timeout.
func (c *grpcClient) waitFollowedPhase(ctx, parent context.Context, follower *machineEventFollower, id, phase string, asked *clusterpb.Doing, baseline *clusterpb.LastCalledOff) (*Machine, error) {
	waitError := func(cur *Machine) error {
		if err := parent.Err(); err != nil {
			return err
		}
		err := ctx.Err()
		if err == nil {
			return nil
		}
		if cur == nil {
			return fmt.Errorf("machine %s wait after %s: %w", id, c.waitTimeout, err)
		}
		return fmt.Errorf("machine %s still %s (wanted %s, waiting: %s) after %s: %w",
			id, cur.Phase, cur.WantedPhase, cur.Waiting, c.waitTimeout, err)
	}
	get := func() (*clusterpb.Placed, error) {
		placed, err := retried(c.machines.Get)(ctx, &machinectlpb.GetRequest{Machine: id})
		if err != nil {
			if ctx.Err() != nil {
				return nil, waitError(nil)
			}
			return nil, wrap("get machine", err)
		}
		return placed, nil
	}
	placed, err := get()
	if err != nil {
		return nil, err
	}
	m, err := toMachine(placed)
	if err != nil {
		return nil, err
	}
	judge := func(placed *clusterpb.Placed) (*Machine, bool, error) {
		cur, err := toMachine(placed)
		if err != nil {
			return nil, false, err
		}
		// A reached phase wins over a call-off event that raced its read.
		if cur.Phase == phase {
			return cur, true, nil
		}
		if calledOff := placed.GetCalledOff(); asked != nil && calledOff != nil && calledOff.GetDoing() == *asked && !proto.Equal(calledOff, baseline) {
			return cur, false, fmt.Errorf("machine %s wait called off during %s: %s", id, calledOff.GetDoing(), calledOff.GetWhy())
		}
		return cur, false, nil
	}
	check := func() (*Machine, bool, error) {
		placed, err := get()
		if err != nil {
			// A transient poll failure (a server blip mid-wait) must not end
			// the wait: the machine may reach its phase a moment later, and
			// the wait's whole job is to outlive such blips. retried()
			// already retried the single Get; this keeps polling until the
			// wait's own deadline answers. Only a non-transient error (or
			// the deadline) ends the wait.
			if transient(err) && ctx.Err() == nil {
				return m, false, nil
			}
			return m, false, err
		}
		cur, done, err := judge(placed)
		if err != nil || done {
			return cur, done, err
		}
		if err := waitError(cur); err != nil {
			return cur, false, err
		}
		return cur, false, nil
	}
	cur, done, err := judge(placed)
	m = cur
	if err != nil || done {
		return m, err
	}

	var events <-chan eventResult
	if follower != nil {
		events = follower.events
	}
	interval := c.pollInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	poll := time.NewTicker(interval)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return m, waitError(m)
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if ev.err != nil {
				events = nil
				continue
			}
			if calledOff := ev.event.GetMachineCalledOff(); calledOff != nil && calledOff.GetMachine() == id {
				// The event can race the phase transition it reports. Never fail
				// a wait whose target phase has already been reached.
				cur, done, err := check()
				if err != nil {
					return cur, err
				}
				if done {
					return cur, nil
				}
				m = cur
				if asked == nil || clusterpb.Doing(calledOff.GetDoing()) == *asked {
					return cur, fmt.Errorf("machine %s wait called off during %s: %s", id, calledOff.GetDoing(), calledOff.GetWhy())
				}
				continue
			}
			if !machineEventRelevant(ev.event, id) {
				continue
			}
			cur, done, err := check()
			if err != nil {
				return cur, err
			}
			m = cur
			if done {
				return cur, nil
			}
		case <-poll.C:
			cur, done, err := check()
			if err != nil {
				return cur, err
			}
			m = cur
			if done {
				return cur, nil
			}
		}
	}
}

type eventResult struct {
	event *clusterctlpb.Event
	err   error
}

type machineEventFollower struct {
	events <-chan eventResult
	close  func()
}

// machineEventStartTimeout bounds how long opening the event stream may take
// before the follow reports a start failure and the wait falls back to
// polling. eventReopenDelay is the first wait between stream reopens after a
// transient drop; the wait doubles after each drop that has delivered no
// event since, with jitter, and never exceeds eventReopenMax including its
// jitter. A stream that delivered an event again resets the escalation.
const (
	machineEventStartTimeout = 10 * time.Second
	eventReopenDelay         = 100 * time.Millisecond
	eventReopenMax           = 5 * time.Second
)

// eventReopenBackoff waits before reopening the event stream. The wait is
// delay plus jitter spread across the whole interval, capped at max including
// the jitter, so many followers do not retry in lockstep after a server blip
// and none waits longer than the cap. It returns the next delay, doubled and
// capped at max. It returns early when ctx ends.
func eventReopenBackoff(ctx context.Context, delay, max time.Duration) time.Duration {
	wait := delay + time.Duration(rand.Int64N(int64(delay)))
	if wait > max {
		wait = max
	}
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
	return min(2*delay, max)
}

// openMachineEvents starts the stream and waits for its initial metadata,
// when control has fixed its starting position, before returning. An empty id
// follows every machine until a create supplies its ID.
func (c *grpcClient) openMachineEvents(ctx context.Context, id string) (*machineEventFollower, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	startCtx, stopStart := context.WithTimeout(streamCtx, machineEventStartTimeout)
	defer stopStart()
	follower := &machineEventFollower{close: cancel}
	out := make(chan eventResult, 16)
	follower.events = out
	started := make(chan error, 1)
	go func() {
		defer cancel()
		defer close(out)
		c.followMachineEvents(streamCtx, id, out, started)
	}()
	select {
	case err := <-started:
		if err != nil {
			cancel()
			return nil, err
		}
		return follower, nil
	case <-startCtx.Done():
		cancel()
		return nil, startCtx.Err()
	}
}

// followMachineEvents delivers new events. Reconnecting one position back is
// necessary because several events can share Event.at; replayed events at that
// position are deduplicated by their contents, excluding their node-local time.
func (c *grpcClient) followMachineEvents(ctx context.Context, id string, out chan<- eventResult, started chan<- error) {
	var last uint64
	var haveLast bool
	var given []*clusterctlpb.Event
	var again []*clusterctlpb.Event
	follow := true
	// delivered tracks whether the current stream handed the follower an
	// event: the reopen delay resets only after a stream has delivered one,
	// not on every drop. reopen is the next reopen delay, escalated across
	// drops and never reset by a drop itself.
	delivered := false
	reopen := eventReopenDelay
	open := func() (grpc.ServerStreamingClient[clusterctlpb.Event], error) {
		req := &clusterctlpb.EventsRequest{Follow: &follow}
		if id != "" {
			req.Machine = &id
		}
		if haveLast {
			after := uint64(0)
			if last > 0 {
				after = last - 1
			}
			req.After = &after
			again = append(again[:0], given...)
		}
		return c.cluster.Events(ctx, req)
	}
	fresh := func(ev *clusterctlpb.Event) bool {
		said := proto.Clone(ev).(*clusterctlpb.Event)
		said.Time = nil
		at := ev.GetAt()
		if haveLast && at < last {
			return false
		}
		if haveLast && at == last {
			for i, previous := range again {
				if proto.Equal(previous, said) {
					again = append(again[:i], again[i+1:]...)
					return false
				}
			}
			given = append(given, said)
			return true
		}
		last, haveLast = at, true
		given = []*clusterctlpb.Event{said}
		again = nil
		return true
	}

	stream, err := open()
	if err == nil {
		_, err = stream.Header()
	}
	select {
	case started <- err:
	case <-ctx.Done():
		return
	}
	if err != nil {
		select {
		case out <- eventResult{err: err}:
		case <-ctx.Done():
		}
		return
	}
	for {
		ev, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// Before the first event there is no replay cursor. Reopening with
			// After omitted would start at "now" and skip the disconnect gap.
			if !transient(err) || !haveLast {
				select {
				case out <- eventResult{err: err}:
				case <-ctx.Done():
				}
				return
			}
			// A stream that has delivered a fresh event again starts the
			// escalation over; backoff must not reset on every drop of a
			// flapping stream, so reopen keeps its place across drops. A
			// replayed duplicate does not count as delivered: a server that
			// replays the same position on every reconnect then drops must
			// not keep the reopen delay from escalating.
			if delivered {
				reopen = eventReopenDelay
				delivered = false
			}
			for {
				reopen = eventReopenBackoff(ctx, reopen, eventReopenMax)
				if ctx.Err() != nil {
					return
				}
				stream, err = open()
				if err == nil {
					_, err = stream.Header()
				}
				if err == nil {
					break
				}
			}
			continue
		}
		// Only a fresh event — one the dedup accepted — counts as the
		// stream having delivered: a replayed duplicate the `fresh` check
		// rejects must not reset the backoff escalation, or a flapping
		// server replaying the same position never escalates past the
		// first delay.
		freshEv := fresh(ev)
		delivered = delivered || freshEv
		if !freshEv {
			continue
		}
		select {
		case out <- eventResult{event: ev}:
		case <-ctx.Done():
			return
		}
	}
}

// machineEventRelevant reports whether an event can change a machine's phase
// or explain why a wait ended.
func machineEventRelevant(ev *clusterctlpb.Event, id string) bool {
	if ev == nil {
		return false
	}
	switch e := ev.GetWhat().(type) {
	case *clusterctlpb.Event_MachinePhase:
		return e.MachinePhase.GetMachine() == id
	case *clusterctlpb.Event_MachineCreated:
		return e.MachineCreated.GetMachine() == id
	case *clusterctlpb.Event_MachineRemoved:
		return e.MachineRemoved.GetMachine() == id
	case *clusterctlpb.Event_MachineCalledOff:
		return e.MachineCalledOff.GetMachine() == id
	case *clusterctlpb.Event_MachineMoved:
		return e.MachineMoved.GetMachine() == id
	case *clusterctlpb.Event_Changed:
		return e.Changed.GetOf() == clusterctlpb.Changed_OF_MACHINE && e.Changed.GetId() == id
	default:
		return false
	}
}

func (c *grpcClient) GetMachine(ctx context.Context, id string) (*Machine, error) {
	return getOneE(ctx, "get machine", retried(c.machines.Get), &machinectlpb.GetRequest{Machine: id}, toMachine)
}

func (c *grpcClient) ListMachines(ctx context.Context, m *Matching) ([]*Machine, error) {
	return listAllE(ctx, "list machines", retried(c.machines.List), &machinectlpb.ListRequest{Matching: matching(m)},
		(*machinectlpb.ListAnswer).GetMachines, toMachine)
}

func (c *grpcClient) UpdateMachine(ctx context.Context, id string, d Described) (*Machine, error) {
	return getOneE(ctx, "update machine", grpcCall(c.machines.Update),
		&machinectlpb.UpdateRequest{Machine: id, Described: described(d)}, toMachine)
}

func (c *grpcClient) SetMachineEgress(ctx context.Context, id, netName string, egress *Egress) (*Machine, error) {
	proto, err := egressToProto(egress)
	if err != nil {
		return nil, fmt.Errorf("set machine egress on %s: %w", id, err)
	}
	req := &machinectlpb.EgressRequest{Machine: id, Net: netName, Egress: proto}
	return getOneE(ctx, "set machine egress", grpcCall(c.machines.Egress), req, toMachine)
}

func (c *grpcClient) ResizeMachine(ctx context.Context, id string, cpus uint32, memoryBytes uint64) (*Machine, error) {
	req := &machinectlpb.ResizeRequest{Machine: id}
	if cpus > 0 {
		req.Cpus = &cpus
	}
	if memoryBytes > 0 {
		req.Memory = &memoryBytes
	}
	return getOneE(ctx, "resize machine", grpcCall(c.machines.Resize), req, toMachine)
}

func (c *grpcClient) WaitMachinePhase(ctx context.Context, id, phase string) (*Machine, error) {
	return c.waitPhase(ctx, id, phase)
}

// waitMachineMutation starts following before asking for the operation, so a
// call-off immediately after the mutation cannot fall behind the subscription.
func (c *grpcClient) waitMachineMutation(ctx context.Context, id, phase string, asked *clusterpb.Doing, baseline bool, mutate func(context.Context) error, verb string) (*Machine, error) {
	// One timeout covers follower startup, the mutation and the wait.
	opCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	follower, err := c.openMachineEvents(opCtx, id)
	if err == nil {
		defer follower.close()
	} else {
		follower = nil
	}
	var before *clusterpb.LastCalledOff
	if baseline {
		placed, err := retried(c.machines.Get)(opCtx, &machinectlpb.GetRequest{Machine: id})
		if err != nil {
			return nil, wrap("get machine before "+verb, err)
		}
		if calledOff := placed.GetCalledOff(); calledOff != nil {
			before = proto.Clone(calledOff).(*clusterpb.LastCalledOff)
		}
	}
	if err := mutate(opCtx); err != nil {
		return nil, wrap(verb, err)
	}
	return c.waitFollowedPhase(opCtx, ctx, follower, id, phase, asked, before)
}

func (c *grpcClient) StartMachine(ctx context.Context, id string) (*Machine, error) {
	asked := clusterpb.Doing_DOING_START
	return c.waitMachineMutation(ctx, id, "running", &asked, false, func(ctx context.Context) error {
		_, err := c.machines.Start(ctx, &machinectlpb.StartRequest{Machine: id})
		return err
	}, "start machine")
}

// StopMachine stops the machine and waits until it is stopped, so a change
// after it (egress, the next start) applies to the machine in its new phase.
func (c *grpcClient) StopMachine(ctx context.Context, id string, force bool) (*Machine, error) {
	return c.waitMachineMutation(ctx, id, "stopped", nil, false, func(ctx context.Context) error {
		_, err := c.machines.Stop(ctx, &machinectlpb.StopRequest{Machine: id, Force: &force})
		return err
	}, "stop machine")
}

func (c *grpcClient) PauseMachine(ctx context.Context, id string) (*Machine, error) {
	return c.waitMachineMutation(ctx, id, "paused", nil, false, func(ctx context.Context) error {
		_, err := c.machines.Pause(ctx, &machinectlpb.PauseRequest{Machine: id})
		return err
	}, "pause machine")
}

func (c *grpcClient) HibernateMachine(ctx context.Context, id string) (*Machine, error) {
	asked := clusterpb.Doing_DOING_HIBERNATION
	return c.waitMachineMutation(ctx, id, "hibernated", &asked, false, func(ctx context.Context) error {
		_, err := c.machines.Hibernate(ctx, &machinectlpb.HibernateRequest{Machine: id})
		return err
	}, "hibernate machine")
}

func (c *grpcClient) ResumeMachine(ctx context.Context, id string) (*Machine, error) {
	return c.waitMachineMutation(ctx, id, "running", nil, false, func(ctx context.Context) error {
		_, err := c.machines.Resume(ctx, &machinectlpb.ResumeRequest{Machine: id})
		return err
	}, "resume machine")
}

func (c *grpcClient) WakeMachine(ctx context.Context, id string) (*Machine, error) {
	asked := clusterpb.Doing_DOING_START
	return c.waitMachineMutation(ctx, id, "running", &asked, true, func(ctx context.Context) error {
		_, err := c.machines.Wake(ctx, &machinectlpb.WakeRequest{Machine: id})
		return err
	}, "wake machine")
}

func (c *grpcClient) RemoveMachine(ctx context.Context, id string) error {
	// Disks the machine had stay behind (RemoveAnswer.left); they are
	// their own resources in Terraform and are removed separately.
	_, err := c.machines.Remove(ctx, &machinectlpb.RemoveRequest{Machine: id})
	return wrap("remove machine", err)
}
