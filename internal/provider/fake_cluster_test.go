package provider

import (
	"context"
	"fmt"
	"maps"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	diskpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/diskpb"
	insidepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/insidepb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	networkpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/networkpb"
	pointctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/pointpb"
	registrypb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/registrypb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// fakeCluster is an in-memory stand-in for the virtax control API: the same
// RPCs over plain gRPC on a loopback port, answering out of three maps. The
// provider's resources run against it through the real client.Dial (the
// endpoint is host:port, the API's tunnels-and-tests form), so a test
// exercises every layer down to the wire without a cluster or a key.
//
// Objects are ready the moment they are created — a machine answers running,
// a disk ready — so the client's waits return on their first Get and no test
// needs the event stream. Only the RPCs the tested paths call are served;
// anything else answers Unimplemented.
type fakeCluster struct {
	mu         sync.Mutex
	seq        int
	networks   map[string]*machinepb.Network
	disks      map[string]*machinepb.Disk
	machines   map[string]*clusterpb.Placed
	points     map[string]*machinepb.Point
	registries map[string]*machinepb.RegistryCredential
	// version, rules and raising are what the fake's Version RPC answers:
	// the build string the provider's Configure grounds on.
	version string
	rules   uint32
	raising bool
	// execs records one entry per inside Exec stream the fake served: the
	// machine asked for, the stdin fed, and what the command printed and
	// exited with. handler decides what a stream answers.
	execs   []fakeExec
	handler func(*fakeExec) fakeExecAnswer
}

// fakeExec is one recorded exec stream.
type fakeExec struct {
	Machine string
	Command []string
	Stdin   []byte
}

// fakeExecAnswer is what the fake answers to one exec stream.
type fakeExecAnswer struct {
	stdout  []byte
	stderr  []byte
	code    int32
	signal  string
	errCode codes.Code // non-OK: the stream fails with this instead of answering
}

// newFakeCluster serves a fakeCluster on a loopback port for the length of
// the test and returns it with a client dialed the way the provider dials a
// cluster given host:port.
func newFakeCluster(t *testing.T) (*fakeCluster, client.Client) {
	t.Helper()
	f := &fakeCluster{
		networks:   map[string]*machinepb.Network{},
		disks:      map[string]*machinepb.Disk{},
		machines:   map[string]*clusterpb.Placed{},
		points:     map[string]*machinepb.Point{},
		registries: map[string]*machinepb.RegistryCredential{},
		version:    "0.1.26",
		rules:      14,
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the fake cluster: %s", err)
	}
	srv := grpc.NewServer()
	networkpb.RegisterNetworkServer(srv, &fakeNetworks{f: f})
	diskpb.RegisterDiskServer(srv, &fakeDisks{f: f})
	machinectlpb.RegisterMachineServer(srv, &fakeMachines{f: f})
	pointctlpb.RegisterPointServer(srv, &fakePoints{f: f})
	insidepb.RegisterInsideServer(srv, &fakeInside{f: f})
	clusterctlpb.RegisterClusterServer(srv, &fakeClusterEvents{f: f})
	registrypb.RegisterRegistryCredentialServer(srv, &fakeRegistries{f: f})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	c, err := client.Dial(client.Config{Endpoint: lis.Addr().String(), WaitTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("dial the fake cluster: %s", err)
	}
	return f, c
}

// Test helpers over the stores. Every read takes the mutex, so they are safe
// beside the handlers running on gRPC goroutines.

func (f *fakeCluster) network(id string) *machinepb.Network {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.networks[id]
}

func (f *fakeCluster) disk(id string) *machinepb.Disk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disks[id]
}

func (f *fakeCluster) machine(id string) *clusterpb.Placed {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.machines[id]
}

// execRecord returns the exec streams the fake has served so far.
func (f *fakeCluster) execRecord() []fakeExec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.execs)
}

// drop removes an object from whichever store holds it, as if it had been
// deleted out of band: the Read that follows must take it out of state.
func (f *fakeCluster) drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.networks, id)
	delete(f.disks, id)
	delete(f.machines, id)
	delete(f.points, id)
	delete(f.registries, id)
}

// registry puts a stored registry credential back (nil when absent), the way
// the other stores' helpers do.
func (f *fakeCluster) registry(id string) *machinepb.RegistryCredential {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registries[id]
}

// seedDisk puts a ready disk in the store directly, for tests that need one
// to exist before the resource under test runs (a machine's boot disk).
func (f *fakeCluster) seedDisk(d *machinepb.Disk) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disks[d.GetId()] = d
}

// applyDescribed writes a create or update's described onto a stored object,
// the way the cluster does: a field the message names is replaced (a
// present-but-empty wrapper clears it), one it does not name is kept.
func fakeApplyDescribed(name *string, labels *map[string]string, tags *[]string, d *machinepb.Described) {
	if d == nil {
		return
	}
	if d.Name != nil {
		*name = d.GetName()
	}
	if d.Labels != nil {
		*labels = maps.Clone(d.Labels.Labels)
	}
	if d.Tags != nil {
		*tags = slices.Clone(d.Tags.Tags)
	}
}

// notFound is the error every lookup miss answers with; the client's wrap
// maps it onto client.ErrNotFound, which is what Read keys on.
func notFound(what string) error {
	return status.Errorf(codes.NotFound, "no such %s", what)
}

// fakeNetworks is the networkpb.NetworkServer half.
type fakeNetworks struct {
	f *fakeCluster
	networkpb.UnimplementedNetworkServer
}

func (s *fakeNetworks) Create(ctx context.Context, req *networkpb.CreateRequest) (*machinepb.Network, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.seq++
	n := &machinepb.Network{Id: fmt.Sprintf("net_%020x", s.f.seq), Name: fmt.Sprintf("net-%d", s.f.seq)}
	fakeApplyDescribed(&n.Name, &n.Labels, &n.Tags, req.GetDescribed())
	if req.Range != nil {
		r := req.GetRange()
		n.Range = &r
	}
	s.f.networks[n.GetId()] = n
	return n, nil
}

func (s *fakeNetworks) Get(ctx context.Context, req *networkpb.GetRequest) (*machinepb.Network, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	n, ok := s.f.networks[req.GetNetwork()]
	if !ok {
		return nil, notFound("network")
	}
	return n, nil
}

func (s *fakeNetworks) List(ctx context.Context, req *networkpb.ListRequest) (*networkpb.ListAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var out []*machinepb.Network
	for _, n := range s.f.networks {
		if name := req.GetMatching().GetName(); name != "" && name != n.GetName() {
			continue
		}
		out = append(out, n)
	}
	return &networkpb.ListAnswer{Networks: out}, nil
}

func (s *fakeNetworks) Update(ctx context.Context, req *networkpb.UpdateRequest) (*machinepb.Network, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	n, ok := s.f.networks[req.GetNetwork()]
	if !ok {
		return nil, notFound("network")
	}
	fakeApplyDescribed(&n.Name, &n.Labels, &n.Tags, req.GetDescribed())
	return n, nil
}

func (s *fakeNetworks) Remove(ctx context.Context, req *networkpb.RemoveRequest) (*networkpb.RemoveAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, ok := s.f.networks[req.GetNetwork()]; !ok {
		return nil, notFound("network")
	}
	delete(s.f.networks, req.GetNetwork())
	return &networkpb.RemoveAnswer{Removed: req.GetNetwork()}, nil
}

// fakeDisks is the diskpb.DiskServer half.
type fakeDisks struct {
	f *fakeCluster
	diskpb.UnimplementedDiskServer
}

func (s *fakeDisks) Create(ctx context.Context, req *diskpb.CreateRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.seq++
	arch := machinepb.Architecture_ARCHITECTURE_X86_64
	d := &machinepb.Disk{
		Id:           fmt.Sprintf("dsk_%020x", s.f.seq),
		Name:         fmt.Sprintf("dsk-%d", s.f.seq),
		Size:         req.GetSize(),
		Ready:        true,
		Architecture: &arch,
	}
	fakeApplyDescribed(&d.Name, &d.Labels, &d.Tags, req.GetDescribed())
	s.f.disks[d.GetId()] = d
	return d, nil
}

// Copy copies one stored disk, the way a fork's boot-disk copy does.
func (s *fakeDisks) Copy(ctx context.Context, req *diskpb.CopyRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	src, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	s.f.seq++
	d := &machinepb.Disk{
		Id:           fmt.Sprintf("dsk_%020x", s.f.seq),
		Name:         fmt.Sprintf("dsk-%d", s.f.seq),
		Size:         src.GetSize(),
		Ready:        true,
		Architecture: src.Architecture,
	}
	fakeApplyDescribed(&d.Name, &d.Labels, &d.Tags, req.GetDescribed())
	s.f.disks[d.GetId()] = d
	return d, nil
}

func (s *fakeDisks) Get(ctx context.Context, req *diskpb.GetRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	return d, nil
}

func (s *fakeDisks) List(ctx context.Context, req *diskpb.ListRequest) (*diskpb.ListAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var out []*machinepb.Disk
	for _, d := range s.f.disks {
		if name := req.GetMatching().GetName(); name != "" && name != d.GetName() {
			continue
		}
		out = append(out, d)
	}
	return &diskpb.ListAnswer{Disks: out}, nil
}

func (s *fakeDisks) Update(ctx context.Context, req *diskpb.UpdateRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	fakeApplyDescribed(&d.Name, &d.Labels, &d.Tags, req.GetDescribed())
	return d, nil
}

func (s *fakeDisks) Grow(ctx context.Context, req *diskpb.GrowRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	if req.GetSize() < d.GetSize() {
		return nil, status.Errorf(codes.InvalidArgument, "disk %s cannot shrink", d.GetId())
	}
	d.Size = req.GetSize()
	return d, nil
}

func (s *fakeDisks) Pin(ctx context.Context, req *diskpb.PinRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	d.Pinned = &machinepb.Pinned{}
	return d, nil
}

func (s *fakeDisks) Unpin(ctx context.Context, req *diskpb.UnpinRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	d.Pinned = nil
	return d, nil
}

// Ready answers immediately with the ready disk: the fake's disks are ready
// the moment they are created, so the client's wait returns at once.
func (s *fakeDisks) Ready(ctx context.Context, req *diskpb.ReadyRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.disks[req.GetDisk()]
	if !ok {
		return nil, notFound("disk")
	}
	return d, nil
}

func (s *fakeDisks) Remove(ctx context.Context, req *diskpb.RemoveRequest) (*diskpb.RemoveAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, ok := s.f.disks[req.GetDisk()]; !ok {
		return nil, notFound("disk")
	}
	delete(s.f.disks, req.GetDisk())
	return &diskpb.RemoveAnswer{Removed: req.GetDisk()}, nil
}

// fakeMachines is the machinectlpb.MachineServer half. Phase moves land at
// once: Start, Resume and Wake answer running, Stop answers stopped, so the
// client's waitPhase returns on its first Get.
type fakeMachines struct {
	f *fakeCluster
	machinectlpb.UnimplementedMachineServer
}

func (s *fakeMachines) Create(ctx context.Context, req *machinectlpb.CreateRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var (
		bootDisk string
		size     *machinepb.Size
		kind     = machinepb.Kind_KIND_OCI
		inside   *machinepb.Inside
	)
	switch from := req.GetStart().GetFrom().(type) {
	case *machinepb.Start_Oci:
		bootDisk, size, inside = from.Oci.GetDisk(), from.Oci.GetSize(), from.Oci.GetInside()
	case *machinepb.Start_Efi:
		bootDisk, size, kind = from.Efi.GetDisk(), from.Efi.GetSize(), machinepb.Kind_KIND_EFI
	case *machinepb.Start_Point:
		bootDisk = from.Point.GetDisk()
	default:
		return nil, status.Error(codes.InvalidArgument, "start: one of oci, efi or point is required")
	}
	if bootDisk == "" {
		return nil, status.Error(codes.InvalidArgument, "start: disk is required")
	}
	if _, ok := s.f.disks[bootDisk]; !ok {
		return nil, notFound("disk")
	}
	s.f.seq++
	m := &clusterpb.Placed{
		Id:     fmt.Sprintf("mch_%020x", s.f.seq),
		Name:   fmt.Sprintf("mch-%d", s.f.seq),
		Shape:  &machinepb.Shape{Cpus: size.GetCpus(), Memory: size.GetMemory(), Kind: kind},
		Inside: inside,
	}
	if most := size.GetMost(); most != nil {
		m.Shape.Most = &machinepb.Most{Cpus: most.GetCpus(), Memory: most.GetMemory()}
	}
	fakeApplyDescribed(&m.Name, &m.Labels, &m.Tags, req.GetDescribed())
	for _, dev := range req.GetDevices() {
		if net := dev.GetNet(); net != nil {
			m.Shape.Devices = append(m.Shape.Devices, &machinepb.Device{
				Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
					Name:    net.GetName(),
					Network: net.GetNetwork(),
					Egress:  net.GetEgress(),
				}},
			})
		}
	}
	m.Phase, m.Wanted = machinepb.Phase_PHASE_RUNNING, machinepb.Phase_PHASE_RUNNING
	s.f.machines[m.GetId()] = m
	return m, nil
}

func (s *fakeMachines) Get(ctx context.Context, req *machinectlpb.GetRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	m, ok := s.f.machines[req.GetMachine()]
	if !ok {
		return nil, notFound("machine")
	}
	return m, nil
}

func (s *fakeMachines) List(ctx context.Context, req *machinectlpb.ListRequest) (*machinectlpb.ListAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var out []*clusterpb.Placed
	for _, m := range s.f.machines {
		if name := req.GetMatching().GetName(); name != "" && name != m.GetName() {
			continue
		}
		out = append(out, m)
	}
	return &machinectlpb.ListAnswer{Machines: out}, nil
}

func (s *fakeMachines) Update(ctx context.Context, req *machinectlpb.UpdateRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	m, ok := s.f.machines[req.GetMachine()]
	if !ok {
		return nil, notFound("machine")
	}
	fakeApplyDescribed(&m.Name, &m.Labels, &m.Tags, req.GetDescribed())
	return m, nil
}

// setPhase lands a phase move at once, wanted included, so a wait for the
// phase reads it on its first Get.
func (s *fakeMachines) setPhase(id string, ph machinepb.Phase) (*clusterpb.Placed, error) {
	m, ok := s.f.machines[id]
	if !ok {
		return nil, notFound("machine")
	}
	m.Phase, m.Wanted = ph, ph
	return m, nil
}

func (s *fakeMachines) Start(ctx context.Context, req *machinectlpb.StartRequest) (*clusterpb.Wanted, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, err := s.setPhase(req.GetMachine(), machinepb.Phase_PHASE_RUNNING); err != nil {
		return nil, err
	}
	return &clusterpb.Wanted{Machine: req.GetMachine(), Wanted: machinepb.Phase_PHASE_RUNNING}, nil
}

func (s *fakeMachines) Stop(ctx context.Context, req *machinectlpb.StopRequest) (*clusterpb.Wanted, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, err := s.setPhase(req.GetMachine(), machinepb.Phase_PHASE_STOPPED); err != nil {
		return nil, err
	}
	return &clusterpb.Wanted{Machine: req.GetMachine(), Wanted: machinepb.Phase_PHASE_STOPPED}, nil
}

func (s *fakeMachines) Resume(ctx context.Context, req *machinectlpb.ResumeRequest) (*clusterpb.Wanted, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, err := s.setPhase(req.GetMachine(), machinepb.Phase_PHASE_RUNNING); err != nil {
		return nil, err
	}
	return &clusterpb.Wanted{Machine: req.GetMachine(), Wanted: machinepb.Phase_PHASE_RUNNING}, nil
}

func (s *fakeMachines) Wake(ctx context.Context, req *machinectlpb.WakeRequest) (*clusterpb.Wanted, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, err := s.setPhase(req.GetMachine(), machinepb.Phase_PHASE_RUNNING); err != nil {
		return nil, err
	}
	return &clusterpb.Wanted{Machine: req.GetMachine(), Wanted: machinepb.Phase_PHASE_RUNNING}, nil
}

func (s *fakeMachines) Resize(ctx context.Context, req *machinectlpb.ResizeRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	m, ok := s.f.machines[req.GetMachine()]
	if !ok {
		return nil, notFound("machine")
	}
	if cpus := req.GetCpus(); cpus != 0 {
		m.Shape.Cpus = cpus
	}
	if mem := req.GetMemory(); mem != 0 {
		m.Shape.Memory = mem
	}
	return m, nil
}

func (s *fakeMachines) Egress(ctx context.Context, req *machinectlpb.EgressRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	m, ok := s.f.machines[req.GetMachine()]
	if !ok {
		return nil, notFound("machine")
	}
	for _, dev := range m.Shape.GetDevices() {
		if net := dev.GetNet(); net != nil && net.GetName() == req.GetNet() {
			net.Egress = req.GetEgress()
			return m, nil
		}
	}
	return nil, status.Errorf(codes.InvalidArgument, "machine %s has no net device %q", m.GetId(), req.GetNet())
}

func (s *fakeMachines) Remove(ctx context.Context, req *machinectlpb.RemoveRequest) (*machinectlpb.RemoveAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, ok := s.f.machines[req.GetMachine()]; !ok {
		return nil, notFound("machine")
	}
	delete(s.f.machines, req.GetMachine())
	return &machinectlpb.RemoveAnswer{Removed: req.GetMachine()}, nil
}

// Capture captures a point of a stored machine: the point is ready at once,
// holds a frozen boot disk the cluster keeps itself (stored here too, so a
// fork's copy can read it), and names the machine it came from.
func (s *fakeMachines) Capture(ctx context.Context, req *machinectlpb.CaptureRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	m, ok := s.f.machines[req.GetMachine()]
	if !ok {
		return nil, notFound("machine")
	}
	s.f.seq++
	boot := fmt.Sprintf("dsk_%020x", s.f.seq)
	frozen := &machinepb.Disk{Id: boot, Name: "frozen-" + boot, Ready: true}
	s.f.disks[boot] = frozen
	p := &machinepb.Point{
		Id:     fmt.Sprintf("pnt_%020x", s.f.seq),
		Of:     m.GetId(),
		Ready:  true,
		Disks:  []*machinepb.PointDisk{{Name: "boot", Disk: boot}},
		Inside: m.GetInside(),
	}
	fakeApplyDescribed(&p.Name, &p.Labels, &p.Tags, req.GetDescribed())
	s.f.points[p.GetId()] = p
	return p, nil
}

// fakeInside is the insidepb.InsideServer half: Environment sets a stopped
// machine's environment; Exec records the stream and answers whatever the
// cluster's handler (or the default) says.
type fakeInside struct {
	f *fakeCluster
	insidepb.UnimplementedInsideServer
}

func (s *fakeInside) Environment(ctx context.Context, req *insidepb.EnvironmentRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	m, ok := s.f.machines[req.GetMachine()]
	if !ok {
		return nil, notFound("machine")
	}
	if m.Inside == nil {
		m.Inside = &machinepb.Inside{}
	}
	m.Inside.Environment = req.GetEnvironment()
	return m, nil
}

// Exec serves one command run: the start message names the machine and the
// command, the typed messages carry stdin, and the answer is what the
// cluster's handler says (by default: the machine ran nothing, exit 0).
func (s *fakeInside) Exec(stream grpc.BidiStreamingServer[insidepb.ExecRequest, insidepb.Written]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	start := req.GetStart()
	if start == nil {
		return status.Error(codes.InvalidArgument, "exec: the first message must be a start")
	}
	exec := fakeExec{Machine: start.GetMachine(), Command: start.GetExec().GetCommand()}
	for {
		req, err := stream.Recv()
		if err != nil {
			break
		}
		if b := req.GetTyped().GetBytes(); req.GetTyped().GetBytes() != nil {
			exec.Stdin = append(exec.Stdin, b...)
		}
		if req.GetTyped().GetEnd() {
			break
		}
	}
	s.f.mu.Lock()
	s.f.execs = append(s.f.execs, exec)
	handler := s.f.handler
	s.f.mu.Unlock()
	answer := fakeExecAnswer{code: 0}
	if handler != nil {
		answer = handler(&exec)
	}
	if answer.errCode != codes.OK {
		return status.Error(answer.errCode, "exec: the fake refused this stream")
	}
	if len(answer.stdout) > 0 {
		if err := stream.Send(&insidepb.Written{Written: &insidepb.Written_Output{Output: answer.stdout}}); err != nil {
			return err
		}
	}
	if len(answer.stderr) > 0 {
		if err := stream.Send(&insidepb.Written{Written: &insidepb.Written_Errors{Errors: answer.stderr}}); err != nil {
			return err
		}
	}
	if answer.signal != "" {
		return stream.Send(&insidepb.Written{Written: &insidepb.Written_Exited{
			Exited: &insidepb.Exited{Exited: &insidepb.Exited_Signal{Signal: answer.signal}},
		}})
	}
	return stream.Send(&insidepb.Written{Written: &insidepb.Written_Exited{
		Exited: &insidepb.Exited{Exited: &insidepb.Exited_Code{Code: answer.code}},
	}})
}

// fakePoints is the pointpb.PointServer half: points in a map, ready the
// moment Capture lands them, Remove/Capure served the way the cluster does.
type fakePoints struct {
	f *fakeCluster
	pointctlpb.UnimplementedPointServer
}

func (s *fakePoints) Get(ctx context.Context, req *pointctlpb.GetRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	p, ok := s.f.points[req.GetPoint()]
	if !ok {
		return nil, notFound("point")
	}
	return p, nil
}

func (s *fakePoints) List(ctx context.Context, req *pointctlpb.ListRequest) (*pointctlpb.ListAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var out []*machinepb.Point
	for _, p := range s.f.points {
		if name := req.GetMatching().GetName(); name != "" && name != p.GetName() {
			continue
		}
		out = append(out, p)
	}
	return &pointctlpb.ListAnswer{Points: out}, nil
}

func (s *fakePoints) Ready(ctx context.Context, req *pointctlpb.ReadyRequest) (*machinepb.Point, error) {
	return s.Get(ctx, &pointctlpb.GetRequest{Point: req.GetPoint()})
}

func (s *fakePoints) Update(ctx context.Context, req *pointctlpb.UpdateRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	p, ok := s.f.points[req.GetPoint()]
	if !ok {
		return nil, notFound("point")
	}
	fakeApplyDescribed(&p.Name, &p.Labels, &p.Tags, req.GetDescribed())
	return p, nil
}

func (s *fakePoints) Remove(ctx context.Context, req *pointctlpb.RemoveRequest) (*pointctlpb.RemoveAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	p, ok := s.f.points[req.GetPoint()]
	if !ok {
		return nil, notFound("point")
	}
	// The frozen disks are the point's own; they go with it.
	for _, pd := range p.GetDisks() {
		delete(s.f.disks, pd.GetDisk())
	}
	delete(s.f.points, req.GetPoint())
	return &pointctlpb.RemoveAnswer{Removed: req.GetPoint()}, nil
}

func (s *fakePoints) Pin(ctx context.Context, req *pointctlpb.PinRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	p, ok := s.f.points[req.GetPoint()]
	if !ok {
		return nil, notFound("point")
	}
	p.Pinned = &machinepb.Pinned{}
	return p, nil
}

func (s *fakePoints) Unpin(ctx context.Context, req *pointctlpb.UnpinRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	p, ok := s.f.points[req.GetPoint()]
	if !ok {
		return nil, notFound("point")
	}
	p.Pinned = nil
	return p, nil
}

// fakeClusterEvents is the clusterpb.ClusterServer half: acknowledge the
// subscription, then hold the stream open until the client hangs up. No event
// ever arrives — the fake lands every phase move at once, so a wait is
// answered by the first Get and never follows the stream. Version answers
// with the fake's build, so a Configure against the fake can exercise the
// provider's version grounding.
type fakeClusterEvents struct {
	f *fakeCluster
	clusterctlpb.UnimplementedClusterServer
}

func (s *fakeClusterEvents) Version(ctx context.Context, req *clusterctlpb.VersionRequest) (*clusterctlpb.VersionAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	ans := &clusterctlpb.VersionAnswer{Build: s.f.version, Rules: s.f.rules}
	if s.f.raising {
		ans.Raise = &clusterctlpb.Raise{}
	}
	return ans, nil
}

func (s *fakeClusterEvents) Events(req *clusterctlpb.EventsRequest, srv grpc.ServerStreamingServer[clusterctlpb.Event]) error {
	if err := srv.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	<-srv.Context().Done()
	return nil
}

// fakeRegistries is the registrypb.RegistryCredentialServer half: registry
// credentials in a map, Create/Get/List/Update/Remove served the way the
// cluster does.
type fakeRegistries struct {
	f *fakeCluster
	registrypb.UnimplementedRegistryCredentialServer
}

func (s *fakeRegistries) Create(ctx context.Context, req *registrypb.CreateRequest) (*machinepb.RegistryCredential, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.seq++
	c := &machinepb.RegistryCredential{
		Id:       fmt.Sprintf("rgc_%020x", s.f.seq),
		Registry: req.GetRegistry(),
		Username: req.GetUsername(),
	}
	if sec := req.GetSecret(); sec != nil {
		c.Secret = &machinepb.SecretRef{Store: sec.GetStore(), Name: sec.GetName()}
	}
	fakeApplyDescribed(&c.Name, &c.Labels, &c.Tags, req.GetDescribed())
	s.f.registries[c.GetId()] = c
	return c, nil
}

func (s *fakeRegistries) Get(ctx context.Context, req *registrypb.GetRequest) (*machinepb.RegistryCredential, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	c, ok := s.f.registries[req.GetCredential()]
	if !ok {
		return nil, notFound("registry credential")
	}
	return c, nil
}

func (s *fakeRegistries) List(ctx context.Context, req *registrypb.ListRequest) (*registrypb.ListAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var out []*machinepb.RegistryCredential
	for _, c := range s.f.registries {
		if name := req.GetMatching().GetName(); name != "" && name != c.GetName() {
			continue
		}
		out = append(out, c)
	}
	return &registrypb.ListAnswer{Credentials: out}, nil
}

func (s *fakeRegistries) Update(ctx context.Context, req *registrypb.UpdateRequest) (*machinepb.RegistryCredential, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	c, ok := s.f.registries[req.GetCredential()]
	if !ok {
		return nil, notFound("registry credential")
	}
	// A field the message names is replaced (a present-but-empty wrapper
	// clears it), one it does not name is kept — the same rule as Described.
	if req.Username != nil {
		c.Username = req.GetUsername()
	}
	if sec := req.GetSecret(); sec != nil {
		c.Secret = &machinepb.SecretRef{Store: sec.GetStore(), Name: sec.GetName()}
	}
	fakeApplyDescribed(&c.Name, &c.Labels, &c.Tags, req.GetDescribed())
	return c, nil
}

func (s *fakeRegistries) Remove(ctx context.Context, req *registrypb.RemoveRequest) (*registrypb.RemoveAnswer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if _, ok := s.f.registries[req.GetCredential()]; !ok {
		return nil, notFound("registry credential")
	}
	delete(s.f.registries, req.GetCredential())
	return &registrypb.RemoveAnswer{Removed: req.GetCredential()}, nil
}
