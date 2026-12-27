package client

import (
	"context"
	"fmt"
	"strconv"
	"time"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

func phaseName(p machinepb.Phase) string {
	switch p {
	case machinepb.Phase_PHASE_RUNNING:
		return "running"
	case machinepb.Phase_PHASE_PAUSED:
		return "paused"
	case machinepb.Phase_PHASE_HIBERNATED:
		return "hibernated"
	default:
		return "stopped"
	}
}

func toMachine(p *clusterpb.Placed) *Machine {
	m := &Machine{
		ID: p.GetId(), Name: p.GetName(), Labels: p.GetLabels(), Tags: p.GetTags(),
		Phase: phaseName(p.GetPhase()), WantedPhase: phaseName(p.GetWanted()),
		On: p.GetOn(), FromPoint: p.GetFrom(), Waiting: p.GetWaiting(),
	}
	m.Inside = insideFromProto(p.GetInside())
	if shape := p.GetShape(); shape != nil {
		m.CPUs = shape.GetCpus()
		m.MemoryBytes = shape.GetMemory()
		if most := shape.GetMost(); most != nil {
			m.MaxCPUs = most.GetCpus()
			m.MaxMemory = most.GetMemory()
		}
		m.Kind = "oci"
		if shape.GetKind() == machinepb.Kind_KIND_EFI {
			m.Kind = "efi"
		}
		for _, dev := range shape.GetDevices() {
			if block := dev.GetBlock(); block != nil {
				if m.BootDiskID == "" || block.GetName() == "boot" {
					m.BootDiskID = block.GetDisk()
				}
			}
			if net := dev.GetNet(); net != nil {
				if m.NetworkID == "" {
					m.NetworkID = net.GetNetwork()
					m.Egress = egressFromProto(net.GetEgress())
				}
				if m.NetAddress == "" && net.GetAddress() != "" {
					m.NetAddress = net.GetAddress()
				}
			}
		}
	}
	return m
}

// insideFromProto reads back what the cluster says the machine runs. A nil
// Inside (an efi machine) answers nil.
func insideFromProto(in *machinepb.Inside) *Inside {
	if in == nil {
		return nil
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
	return out
}

func egressFromProto(e *machinepb.Egress) *Egress {
	if e == nil {
		return nil
	}
	switch kind := e.GetEgress().(type) {
	case *machinepb.Egress_Everything:
		everything := kind.Everything
		return &Egress{Everything: &everything}
	case *machinepb.Egress_Rules:
		out := &Egress{Rules: make([]EgressRule, 0, len(kind.Rules.GetRules()))}
		for _, r := range kind.Rules.GetRules() {
			rule := EgressRule{
				Action: "allow",
				To:     r.GetTo(),
			}
			if r.GetAction() == machinepb.Rule_ACTION_DENY {
				rule.Action = "deny"
			}
			if r.Protocol != nil {
				switch r.GetProtocol() {
				case machinepb.Rule_PROTOCOL_UDP:
					rule.Protocol = "udp"
				case machinepb.Rule_PROTOCOL_ICMP:
					rule.Protocol = "icmp"
				default:
					rule.Protocol = "tcp"
				}
			}
			for _, pr := range r.GetPorts() {
				switch p := pr.GetPortOrRange().(type) {
				case *machinepb.PortOrRange_Port:
					rule.Ports = append(rule.Ports, PortOrRange{Port: p.Port})
				case *machinepb.PortOrRange_Ports:
					rule.Ports = append(rule.Ports, PortOrRange{From: p.Ports.GetFrom(), To: p.Ports.GetTo(), IsSpan: true})
				}
			}
			out.Rules = append(out.Rules, rule)
		}
		return out
	}
	return nil
}

func egressToProto(e *Egress) *machinepb.Egress {
	if e == nil {
		return nil
	}
	if e.Everything != nil {
		return &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: *e.Everything}}
	}
	rules := &machinepb.Rules{Rules: make([]*machinepb.Rule, 0, len(e.Rules))}
	for _, r := range e.Rules {
		rule := &machinepb.Rule{To: r.To}
		if r.Action == "deny" {
			rule.Action = machinepb.Rule_ACTION_DENY
		} else {
			rule.Action = machinepb.Rule_ACTION_ALLOW
		}
		switch r.Protocol {
		case "tcp":
			proto := machinepb.Rule_PROTOCOL_TCP
			rule.Protocol = &proto
		case "udp":
			proto := machinepb.Rule_PROTOCOL_UDP
			rule.Protocol = &proto
		case "icmp":
			proto := machinepb.Rule_PROTOCOL_ICMP
			rule.Protocol = &proto
		}
		for _, pr := range r.Ports {
			if pr.IsSpan {
				rule.Ports = append(rule.Ports, &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Ports{
					Ports: &machinepb.PortRange{From: pr.From, To: pr.To},
				}})
			} else {
				rule.Ports = append(rule.Ports, &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Port{Port: pr.Port}})
			}
		}
		rules.Rules = append(rules.Rules, rule)
	}
	return &machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: rules}}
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
	start := &machinepb.Start{}
	switch {
	case spec.Start.PointID != "":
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
		if len(spec.Env) > 0 {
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
		egress := egressToProto(spec.Egress)
		if egress == nil {
			egress = &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: true}}
		}
		req.Devices = []*machinepb.Device{{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name:    "net0",
			Network: spec.NetworkID,
			Egress:  egress,
		}}}}
	}
	placed, err := c.machines.Create(ctx, req)
	if err != nil {
		return nil, wrap("create machine", err)
	}
	m := toMachine(placed)
	if !waitRunning {
		return m, nil
	}
	return c.waitPhase(ctx, m.ID, "running")
}

// waitPhase waits until the machine reaches the phase, the wait is called
// off, or the timeout passes. It follows the cluster's event stream (which
// replays kept events for the machine, so a transition between the first Get
// and the stream opening is not missed), and keeps a periodic Get as a
// fallback in case the stream is unavailable or ends early.
func (c *grpcClient) waitPhase(ctx context.Context, id, phase string) (*Machine, error) {
	deadline := time.Now().Add(c.waitTimeout)
	m, err := c.GetMachine(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.Phase == phase {
		return m, nil
	}

	events := c.followMachineEvents(ctx, id)
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()

	check := func() (*Machine, bool, error) {
		cur, err := c.GetMachine(ctx, id)
		if err != nil {
			return nil, false, err
		}
		if cur.Phase == phase {
			return cur, true, nil
		}
		if time.Now().After(deadline) {
			return cur, false, fmt.Errorf("machine %s still %s (wanted %s, waiting: %s) after %s",
				id, cur.Phase, cur.WantedPhase, cur.Waiting, c.waitTimeout)
		}
		return cur, false, nil
	}

	for {
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				// Stream ended: stop selecting on it and fall back to polling.
				events = nil
				continue
			}
			if ev.err != nil {
				events = nil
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

// followMachineEvents opens the Cluster/Events stream for one machine from
// the kept history and delivers events on a channel. A stream that ends before
// the context does (an ingress dropping it) is re-opened from the last kept
// event, so a blip does not hand the wait back to poll-only; the channel
// closes when the context is cancelled, or a re-open fails, and the caller
// then falls back to polling.
func (c *grpcClient) followMachineEvents(ctx context.Context, id string) <-chan eventResult {
	out := make(chan eventResult, 16)
	streamCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		defer close(out)
		var after uint64
		follow := true
		stream, err := c.cluster.Events(streamCtx, &clusterctlpb.EventsRequest{After: &after, Follow: &follow, Machine: &id})
		for {
			if err != nil {
				select {
				case out <- eventResult{err: err}:
				case <-streamCtx.Done():
				}
				return
			}
			ev, err := stream.Recv()
			if err != nil {
				if streamCtx.Err() != nil || !transient(err) {
					select {
					case out <- eventResult{err: err}:
					case <-streamCtx.Done():
					}
					return
				}
				select { // reopen after a transient drop, from the last event seen
				case <-streamCtx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				stream, err = c.cluster.Events(streamCtx, &clusterctlpb.EventsRequest{After: &after, Follow: &follow, Machine: &id})
				if err != nil {
					// A reopen that fails ends the follow: hand the error
					// back and let the caller fall back to polling. Checked
					// here, not at the top of the loop, because that check
					// reads the error from before the first Events call.
					select {
					case out <- eventResult{err: err}:
					case <-streamCtx.Done():
					}
					return
				}
				continue
			}
			after = ev.GetAt()
			select {
			case out <- eventResult{event: ev}:
			case <-streamCtx.Done():
				return
			}
		}
	}()
	return out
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
		return true
	default:
		return false
	}
}

func (c *grpcClient) GetMachine(ctx context.Context, id string) (*Machine, error) {
	return getOne(ctx, "get machine", retried(c.machines.Get), &machinectlpb.GetRequest{Machine: id}, toMachine)
}

func (c *grpcClient) ListMachines(ctx context.Context, m *Matching) ([]*Machine, error) {
	return listAll(ctx, "list machines", retried(c.machines.List), &machinectlpb.ListRequest{Matching: matching(m)},
		(*machinectlpb.ListAnswer).GetMachines, toMachine)
}

func (c *grpcClient) UpdateMachine(ctx context.Context, id string, d Described) (*Machine, error) {
	return getOne(ctx, "update machine", grpcCall(c.machines.Update),
		&machinectlpb.UpdateRequest{Machine: id, Described: described(d)}, toMachine)
}

func (c *grpcClient) SetMachineEgress(ctx context.Context, id, netName string, egress *Egress) (*Machine, error) {
	req := &machinectlpb.EgressRequest{Machine: id, Net: netName, Egress: egressToProto(egress)}
	return getOne(ctx, "set machine egress", grpcCall(c.machines.Egress), req, toMachine)
}

func (c *grpcClient) ResizeMachine(ctx context.Context, id string, cpus uint32, memoryBytes uint64) (*Machine, error) {
	req := &machinectlpb.ResizeRequest{Machine: id}
	if cpus > 0 {
		req.Cpus = &cpus
	}
	if memoryBytes > 0 {
		req.Memory = &memoryBytes
	}
	return getOne(ctx, "resize machine", grpcCall(c.machines.Resize), req, toMachine)
}

func (c *grpcClient) WaitMachinePhase(ctx context.Context, id, phase string) (*Machine, error) {
	return c.waitPhase(ctx, id, phase)
}

func (c *grpcClient) StartMachine(ctx context.Context, id string) (*Machine, error) {
	if _, err := c.machines.Start(ctx, &machinectlpb.StartRequest{Machine: id}); err != nil {
		return nil, wrap("start machine", err)
	}
	return c.waitPhase(ctx, id, "running")
}

// StopMachine stops the machine and waits until it is stopped, so a change
// after it (egress, the next start) applies to the machine in its new phase.
func (c *grpcClient) StopMachine(ctx context.Context, id string, force bool) (*Machine, error) {
	if _, err := c.machines.Stop(ctx, &machinectlpb.StopRequest{Machine: id, Force: &force}); err != nil {
		return nil, wrap("stop machine", err)
	}
	return c.waitPhase(ctx, id, "stopped")
}

func (c *grpcClient) ResumeMachine(ctx context.Context, id string) (*Machine, error) {
	if _, err := c.machines.Resume(ctx, &machinectlpb.ResumeRequest{Machine: id}); err != nil {
		return nil, wrap("resume machine", err)
	}
	return c.waitPhase(ctx, id, "running")
}

func (c *grpcClient) WakeMachine(ctx context.Context, id string) (*Machine, error) {
	if _, err := c.machines.Wake(ctx, &machinectlpb.WakeRequest{Machine: id}); err != nil {
		return nil, wrap("wake machine", err)
	}
	return c.waitPhase(ctx, id, "running")
}

func (c *grpcClient) RemoveMachine(ctx context.Context, id string) error {
	// Disks the machine had stay behind (RemoveAnswer.left); they are
	// their own resources in Terraform and are removed separately.
	_, err := c.machines.Remove(ctx, &machinectlpb.RemoveRequest{Machine: id})
	return wrap("remove machine", err)
}
