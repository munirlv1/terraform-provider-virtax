package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	diskpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/diskpb"
	hostpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/hostpb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	pointpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/pointpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// reviewFake is a small loopback gRPC server for failure-injection tests.
// Each service has its own wrapper so the generated Unimplemented servers do
// not collide; the wrappers share only the explicitly configured responses.
type reviewFake struct {
	mu sync.Mutex

	disk          *machinepb.Disk
	diskCreateErr error
	diskReadyErr  error
	point         *machinepb.Point
	pointReadyErr error
	host          *clusterpb.Host
	hostReadyErr  error
	machine       *clusterpb.Placed
	createRequest *machinectlpb.CreateRequest
	get           func(context.Context, int) (*clusterpb.Placed, error)
	getCalls      int

	event         *clusterctlpb.Event
	eventsStarted chan struct{}
	eventsDone    chan struct{}
}

type reviewDisks struct {
	diskpb.UnimplementedDiskServer
	f *reviewFake
}

func (s *reviewDisks) Create(_ context.Context, _ *diskpb.CreateRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.disk, s.f.diskCreateErr
}

func (s *reviewDisks) FromImage(_ context.Context, _ *diskpb.FromImageRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.disk, s.f.diskCreateErr
}

func (s *reviewDisks) FromUrl(_ context.Context, _ *diskpb.FromUrlRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.disk, s.f.diskCreateErr
}

func (s *reviewDisks) Copy(_ context.Context, _ *diskpb.CopyRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.disk, s.f.diskCreateErr
}

func (s *reviewDisks) Ready(context.Context, *diskpb.ReadyRequest) (*machinepb.Disk, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if s.f.diskReadyErr != nil {
		return nil, s.f.diskReadyErr
	}
	return s.f.disk, nil
}

type reviewPoints struct {
	pointpb.UnimplementedPointServer
	f *reviewFake
}

func (s *reviewPoints) Get(context.Context, *pointpb.GetRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.point, nil
}

func (s *reviewPoints) Ready(context.Context, *pointpb.ReadyRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if s.f.pointReadyErr != nil {
		return nil, s.f.pointReadyErr
	}
	return s.f.point, nil
}

type reviewHosts struct {
	hostpb.UnimplementedHostServer
	f *reviewFake
}

func (s *reviewHosts) Create(context.Context, *hostpb.CreateRequest) (*clusterpb.Host, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.host, nil
}

func (s *reviewHosts) Ready(context.Context, *hostpb.ReadyRequest) (*clusterpb.Host, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if s.f.hostReadyErr != nil {
		return nil, s.f.hostReadyErr
	}
	return s.f.host, nil
}

type reviewMachines struct {
	machinectlpb.UnimplementedMachineServer
	f *reviewFake
}

func (s *reviewMachines) Create(_ context.Context, req *machinectlpb.CreateRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.createRequest = proto.Clone(req).(*machinectlpb.CreateRequest)
	return s.f.machine, nil
}

func (s *reviewMachines) Capture(context.Context, *machinectlpb.CaptureRequest) (*machinepb.Point, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.point, nil
}

func (s *reviewMachines) Get(ctx context.Context, _ *machinectlpb.GetRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	s.f.getCalls++
	call := s.f.getCalls
	get := s.f.get
	m := s.f.machine
	s.f.mu.Unlock()
	if get != nil {
		return get(ctx, call)
	}
	return m, nil
}

func (s *reviewMachines) Start(_ context.Context, req *machinectlpb.StartRequest) (*clusterpb.Wanted, error) {
	return &clusterpb.Wanted{Machine: req.GetMachine()}, nil
}

func (s *reviewMachines) Stop(_ context.Context, req *machinectlpb.StopRequest) (*clusterpb.Wanted, error) {
	return &clusterpb.Wanted{Machine: req.GetMachine()}, nil
}

type reviewEvents struct {
	clusterctlpb.UnimplementedClusterServer
	f *reviewFake
}

func (s *reviewEvents) Events(_ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
	s.f.mu.Lock()
	event := s.f.event
	started := s.f.eventsStarted
	done := s.f.eventsDone
	s.f.mu.Unlock()
	signal := func(ch chan struct{}) {
		if ch == nil {
			return
		}
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	signal(started)
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	if event != nil {
		if err := stream.Send(event); err != nil {
			return err
		}
	}
	<-stream.Context().Done()
	signal(done)
	return nil
}

func newReviewClient(t *testing.T, f *reviewFake, wait time.Duration) *grpcClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer()
	diskpb.RegisterDiskServer(srv, &reviewDisks{f: f})
	pointpb.RegisterPointServer(srv, &reviewPoints{f: f})
	hostpb.RegisterHostServer(srv, &reviewHosts{f: f})
	machinectlpb.RegisterMachineServer(srv, &reviewMachines{f: f})
	clusterctlpb.RegisterClusterServer(srv, &reviewEvents{f: f})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), WaitTimeout: wait})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return dialed.(*grpcClient)
}

func machineEvent(id string) *clusterctlpb.Event {
	return &clusterctlpb.Event{What: &clusterctlpb.Event_MachinePhase{
		MachinePhase: &clusterctlpb.MachinePhase{Machine: id},
	}}
}

func TestCreateDiskReadyErrorReturnsCreatedDisk(t *testing.T) {
	f := &reviewFake{
		disk:         &machinepb.Disk{Id: "dsk_created", Name: "created"},
		diskReadyErr: status.Error(codes.Internal, "ready failed"),
	}
	c := newReviewClient(t, f, time.Second)
	d, err := c.CreateDisk(context.Background(), DiskSource{SizeBytes: 1}, Described{})
	if err == nil || !strings.Contains(err.Error(), "wait for disk ready") {
		t.Fatalf("error = %v, want readiness failure", err)
	}
	if d == nil || d.ID != "dsk_created" || d.Name != "created" {
		t.Fatalf("disk = %+v, want created disk retained", d)
	}
}

// A failing create RPC (FromImage/FromUrl/Copy/Create) is a diagnostic, not
// a panic: the pre-47c7cc4 code lost the post-create err check and
// dereferenced the nil disk in toDisk. Every source variant must return the
// wrapped error and no disk.
func TestCreateDiskSourceRPCErrorIsWrappedNotPanicked(t *testing.T) {
	for _, tt := range []struct {
		name string
		src  DiskSource
	}{
		{name: "image", src: DiskSource{Image: "ubuntu:24.04"}},
		{name: "url", src: DiskSource{URL: "https://example.com/disk.raw"}},
		{name: "copy_of", src: DiskSource{CopyOf: "dsk_src"}},
		{name: "size", src: DiskSource{SizeBytes: 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &reviewFake{diskCreateErr: status.Error(codes.Internal, "storage full")}
			c := newReviewClient(t, f, time.Second)
			d, err := c.CreateDisk(context.Background(), tt.src, Described{})
			if err == nil || !strings.Contains(err.Error(), "create disk") || !strings.Contains(err.Error(), "storage full") {
				t.Fatalf("error = %v, want the wrapped create failure", err)
			}
			if d != nil {
				t.Fatalf("disk = %+v, want nil on a failed create", d)
			}
		})
	}
}

func TestCapturePointReadyErrorReturnsCreatedPoint(t *testing.T) {
	f := &reviewFake{
		point:         &machinepb.Point{Id: "pnt_created", Name: "created"},
		pointReadyErr: status.Error(codes.Internal, "ready failed"),
	}
	c := newReviewClient(t, f, time.Second)
	p, err := c.CapturePoint(context.Background(), "mch_1", Described{})
	if err == nil || !strings.Contains(err.Error(), "wait for point ready") {
		t.Fatalf("error = %v, want readiness failure", err)
	}
	if p == nil || p.ID != "pnt_created" || p.Name != "created" {
		t.Fatalf("point = %+v, want captured point retained", p)
	}
}

func TestCreateHostReadyErrorReturnsCreatedHost(t *testing.T) {
	f := &reviewFake{
		host:         &clusterpb.Host{Id: "hst_created", Name: "created"},
		hostReadyErr: status.Error(codes.Internal, "ready failed"),
	}
	c := newReviewClient(t, f, time.Second)
	h, err := c.CreateHost(context.Background(), HostSpec{Hostname: "example.com"})
	if err == nil || !strings.Contains(err.Error(), "wait for host ready") {
		t.Fatalf("error = %v, want readiness failure", err)
	}
	if h == nil || h.ID != "hst_created" || h.Name != "created" {
		t.Fatalf("host = %+v, want created host retained", h)
	}
}

func TestCreateMachineInitialGetErrorReturnsCreatedMachine(t *testing.T) {
	f := &reviewFake{machine: &clusterpb.Placed{Id: "mch_created", Name: "created"}}
	f.get = func(context.Context, int) (*clusterpb.Placed, error) {
		return nil, status.Error(codes.Internal, "get failed")
	}
	c := newReviewClient(t, f, time.Second)
	m, err := c.CreateMachine(context.Background(), MachineSpec{Start: MachineStart{DiskID: "dsk_1"}}, true)
	if err == nil || !strings.Contains(err.Error(), "get failed") {
		t.Fatalf("error = %v, want initial Get failure", err)
	}
	if m == nil || m.ID != "mch_created" || m.Name != "created" {
		t.Fatalf("machine = %+v, want created machine retained", m)
	}
}

func TestCreateMachineSendsFullOCIInside(t *testing.T) {
	f := &reviewFake{machine: &clusterpb.Placed{Id: "mch_created"}}
	c := newReviewClient(t, f, time.Second)
	_, err := c.CreateMachine(context.Background(), MachineSpec{
		Start:       MachineStart{DiskID: "dsk_1"},
		CPUs:        2,
		MemoryBytes: 4096,
		MaxCPUs:     4,
		MaxMemory:   8192,
		Command:     []string{"/bin/sh", "-c"},
		Args:        []string{"echo hello"},
		Environment: &MachineEnvironment{
			Env: map[string]EnvValue{
				"LITERAL": {Value: "visible"},
				"TOKEN":   {Secret: &SecretRef{Store: "store-a", Name: "token"}},
			},
			EnvFrom: []string{"store-a", "store-b"},
			Files: []SecretFile{{
				Path: "/run/config", Secret: SecretRef{Store: "store-b", Name: "config"},
				Mode: "0400", User: "root",
			}},
		},
	}, false)
	if err != nil {
		t.Fatalf("CreateMachine: %v", err)
	}

	maxCPUs, maxMemory := uint32(4), uint64(8192)
	mode, user := uint32(0o400), "root"
	want := &machinectlpb.CreateRequest{
		Start: &machinepb.Start{From: &machinepb.Start_Oci{Oci: &machinepb.FromOci{
			Disk: "dsk_1",
			Size: &machinepb.Size{
				Cpus: 2, Memory: 4096,
				Most: &machinepb.MostGiven{Cpus: &maxCPUs, Memory: &maxMemory},
			},
			Inside: &machinepb.Inside{
				Run: &machinepb.Run{Command: []string{"/bin/sh", "-c"}, Args: []string{"echo hello"}},
				Environment: &machinepb.Environment{
					Env: map[string]*machinepb.EnvValue{
						"LITERAL": {EnvValue: &machinepb.EnvValue_Value{Value: "visible"}},
						"TOKEN": {EnvValue: &machinepb.EnvValue_Secret{Secret: &machinepb.SecretRef{
							Store: "store-a", Name: "token",
						}}},
					},
					EnvFrom: []string{"store-a", "store-b"},
					Files: []*machinepb.SecretFile{{
						Path:   "/run/config",
						Secret: &machinepb.SecretRef{Store: "store-b", Name: "config"},
						Mode:   &mode, User: &user,
					}},
				},
			},
		}}},
		Described: &machinepb.Described{},
	}
	f.mu.Lock()
	got := f.createRequest
	f.mu.Unlock()
	if !proto.Equal(got, want) {
		t.Fatalf("CreateRequest = %v, want %v", got, want)
	}
}

func TestCreateMachineNilEgressLeavesPolicyUnsaid(t *testing.T) {
	f := &reviewFake{machine: &clusterpb.Placed{Id: "mch_created"}}
	c := newReviewClient(t, f, time.Second)
	_, err := c.CreateMachine(context.Background(), MachineSpec{
		Start: MachineStart{DiskID: "dsk_1"}, NetworkID: "net_1",
	}, false)
	if err != nil {
		t.Fatalf("CreateMachine: %v", err)
	}
	f.mu.Lock()
	req := f.createRequest
	f.mu.Unlock()
	if len(req.GetDevices()) != 1 || req.GetDevices()[0].GetNet() == nil {
		t.Fatalf("devices = %v, want one net device", req.GetDevices())
	}
	if egress := req.GetDevices()[0].GetNet().GetEgress(); egress != nil {
		t.Fatalf("egress = %v, want nil so the cluster default applies", egress)
	}
}

func TestGetPointPreservesInside(t *testing.T) {
	mode, user := uint32(0o400), "root"
	f := &reviewFake{point: &machinepb.Point{Id: "pnt_1", Inside: &machinepb.Inside{
		Run: &machinepb.Run{Command: []string{"/bin/sh", "-c"}, Args: []string{"echo hello"}},
		Environment: &machinepb.Environment{
			Env: map[string]*machinepb.EnvValue{
				"LITERAL": {EnvValue: &machinepb.EnvValue_Value{Value: "visible"}},
				"TOKEN": {EnvValue: &machinepb.EnvValue_Secret{Secret: &machinepb.SecretRef{
					Store: "store-a", Name: "token",
				}}},
			},
			EnvFrom: []string{"store-a", "store-b"},
			Files: []*machinepb.SecretFile{{
				Path:   "/run/config",
				Secret: &machinepb.SecretRef{Store: "store-b", Name: "config"},
				Mode:   &mode, User: &user,
			}},
		},
	}}}
	c := newReviewClient(t, f, time.Second)
	p, err := c.GetPoint(context.Background(), "pnt_1")
	if err != nil {
		t.Fatalf("GetPoint: %v", err)
	}
	want := &Inside{
		Command: []string{"/bin/sh", "-c"},
		Args:    []string{"echo hello"},
		Env: map[string]EnvValue{
			"LITERAL": {Value: "visible"},
			"TOKEN":   {Secret: &SecretRef{Store: "store-a", Name: "token"}},
		},
		EnvFrom: []string{"store-a", "store-b"},
		Files: []SecretFile{{
			Path: "/run/config", Secret: SecretRef{Store: "store-b", Name: "config"},
			Mode: "0400", User: "root",
		}},
	}
	if !reflect.DeepEqual(p.Inside, want) {
		t.Fatalf("Inside = %#v, want %#v", p.Inside, want)
	}
}

func TestToMachineUsesOnlyFirstNetDevice(t *testing.T) {
	firstAddress, secondAddress := "", "10.0.0.2"
	firstEverything, secondEverything := false, true
	m, err := toMachine(&clusterpb.Placed{Shape: &machinepb.Shape{Devices: []*machinepb.Device{
		{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name: "net0", Network: "net-first", Address: &firstAddress,
			Egress: &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: firstEverything}},
		}}},
		{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name: "net1", Network: "net-second", Address: &secondAddress,
			Egress: &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: secondEverything}},
		}}},
	}}})
	if err != nil {
		t.Fatalf("toMachine: %v", err)
	}
	if m.NetworkID != "net-first" {
		t.Errorf("NetworkID = %q, want first device's net-first", m.NetworkID)
	}
	if m.NetAddress != "" {
		t.Errorf("NetAddress = %q, want first device's empty address", m.NetAddress)
	}
	if m.Egress == nil || m.Egress.Everything == nil || *m.Egress.Everything || len(m.Egress.Rules) != 0 {
		t.Errorf("Egress = %+v, want only first device's everything=false", m.Egress)
	}
	if m.NetName != "net0" {
		t.Errorf("NetName = %q, want net0", m.NetName)
	}
}

// The main net device is the one NAMED net0, not merely the first in
// iteration order: a machine whose device order disagrees with its names
// (here net1 first) must be read from net0 — and the name must travel back,
// so an egress update targets the device the read modeled rather than
// whichever device iterates first.
func TestToMachinePicksNet0ByNameOverIterationOrder(t *testing.T) {
	firstAddress, secondAddress := "10.0.0.9", "10.0.0.2"
	firstEverything, secondEverything := true, false
	m, err := toMachine(&clusterpb.Placed{Shape: &machinepb.Shape{Devices: []*machinepb.Device{
		{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name: "net1", Network: "net-second", Address: &firstAddress,
			Egress: &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: firstEverything}},
		}}},
		{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name: "net0", Network: "net-first", Address: &secondAddress,
			Egress: &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: secondEverything}},
		}}},
	}}})
	if err != nil {
		t.Fatalf("toMachine: %v", err)
	}
	if m.NetworkID != "net-first" {
		t.Errorf("NetworkID = %q, want the net0 device's net-first, not the first-iterating net1's net-second", m.NetworkID)
	}
	if m.NetAddress != "10.0.0.2" {
		t.Errorf("NetAddress = %q, want the net0 device's 10.0.0.2", m.NetAddress)
	}
	if m.Egress == nil || m.Egress.Everything == nil || *m.Egress.Everything {
		t.Errorf("Egress = %+v, want the net0 device's everything=false", m.Egress)
	}
	if m.NetName != "net0" {
		t.Errorf("NetName = %q, want net0", m.NetName)
	}
	if len(m.ExtraNets) != 1 || m.ExtraNets[0] != "net1" {
		t.Errorf("ExtraNets = %v, want [net1]", m.ExtraNets)
	}
}

// A machine with no net0 device keeps the first net device — the shape older
// reads modeled — and its name still travels back.
func TestToMachineWithoutNet0KeepsFirstDevice(t *testing.T) {
	onlyEverything := true
	m, err := toMachine(&clusterpb.Placed{Shape: &machinepb.Shape{Devices: []*machinepb.Device{
		{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name: "eth0", Network: "net-eth", Address: nil,
			Egress: &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: onlyEverything}},
		}}},
	}}})
	if err != nil {
		t.Fatalf("toMachine: %v", err)
	}
	if m.NetworkID != "net-eth" || m.NetName != "eth0" {
		t.Errorf("NetworkID/NetName = %q/%q, want net-eth/eth0", m.NetworkID, m.NetName)
	}
	if len(m.ExtraNets) != 0 {
		t.Errorf("ExtraNets = %v, want none", m.ExtraNets)
	}
}

func TestWaitMachinePhaseCalledOffReturnsLastKnownWithoutPolling(t *testing.T) {
	f := &reviewFake{
		event: &clusterctlpb.Event{What: &clusterctlpb.Event_MachineCalledOff{
			MachineCalledOff: &clusterctlpb.MachineCalledOff{
				Machine: "mch_1",
				Doing:   clusterctlpb.MachineCalledOff_DOING_START,
				Why:     "worker drained",
			},
		}},
		eventsStarted: make(chan struct{}, 1),
		eventsDone:    make(chan struct{}, 1),
	}
	f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
		if call > 2 {
			return nil, status.Error(codes.Internal, "unexpected get after called-off event")
		}
		return &clusterpb.Placed{Id: "mch_1", Name: "last-known", Phase: machinepb.Phase_PHASE_STOPPED}, nil
	}
	c := newReviewClient(t, f, 3*time.Second)
	start := time.Now()
	m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("called-off wait returned after %s, want a prompt return", elapsed)
	}
	wantErr := "machine mch_1 wait called off during DOING_START: worker drained"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("error = %v, want %q", err, wantErr)
	}
	if m == nil || m.ID != "mch_1" || m.Name != "last-known" || m.Phase != "stopped" {
		t.Fatalf("machine = %+v, want last-known machine retained", m)
	}
	f.mu.Lock()
	getCalls := f.getCalls
	f.mu.Unlock()
	if getCalls != 2 {
		t.Fatalf("Get calls = %d, want the initial and call-off confirmation Gets", getCalls)
	}
	select {
	case <-f.eventsStarted:
	default:
		t.Fatal("event follower did not start")
	}
	select {
	case <-f.eventsDone:
	case <-time.After(time.Second):
		t.Fatal("event follower was still running after the called-off wait returned")
	}
}

func TestWaitMachinePhaseGetErrorReturnsLastKnownMachine(t *testing.T) {
	f := &reviewFake{
		machine:       &clusterpb.Placed{Id: "mch_1", Phase: machinepb.Phase_PHASE_STOPPED},
		event:         machineEvent("mch_1"),
		eventsStarted: make(chan struct{}, 1),
	}
	f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
		if call == 1 {
			return &clusterpb.Placed{Id: "mch_1", Name: "last-known", Phase: machinepb.Phase_PHASE_STOPPED}, nil
		}
		return nil, status.Error(codes.Internal, "poll failed")
	}
	c := newReviewClient(t, f, time.Second)
	m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	if err == nil || !strings.Contains(err.Error(), "poll failed") {
		t.Fatalf("error = %v, want poll failure", err)
	}
	if m == nil || m.ID != "mch_1" || m.Name != "last-known" || m.Phase != "stopped" {
		t.Fatalf("machine = %+v, want last-known machine retained", m)
	}
}

func TestStartStopMachineWaitErrorReturnsLastKnownMachine(t *testing.T) {
	for _, tc := range []struct {
		name         string
		initialPhase machinepb.Phase
		wantPhase    string
		call         func(*grpcClient) (*Machine, error)
	}{
		{
			name:         "start",
			initialPhase: machinepb.Phase_PHASE_STOPPED,
			wantPhase:    "stopped",
			call: func(c *grpcClient) (*Machine, error) {
				return c.StartMachine(context.Background(), "mch_1")
			},
		},
		{
			name:         "stop",
			initialPhase: machinepb.Phase_PHASE_RUNNING,
			wantPhase:    "running",
			call: func(c *grpcClient) (*Machine, error) {
				return c.StopMachine(context.Background(), "mch_1", false)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &reviewFake{event: machineEvent("mch_1"), eventsStarted: make(chan struct{}, 1)}
			f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
				if call == 1 {
					return &clusterpb.Placed{Id: "mch_1", Name: "last-known", Phase: tc.initialPhase}, nil
				}
				return nil, status.Error(codes.Internal, "poll failed")
			}
			c := newReviewClient(t, f, time.Second)
			m, err := tc.call(c)
			if err == nil || !strings.Contains(err.Error(), "poll failed") {
				t.Fatalf("error = %v, want poll failure", err)
			}
			if m == nil || m.ID != "mch_1" || m.Phase != tc.wantPhase {
				t.Fatalf("machine = %+v, want last-known phase %q", m, tc.wantPhase)
			}
		})
	}
}

func TestCreateMachineWaitTimeoutBoundsStalledInitialGet(t *testing.T) {
	f := &reviewFake{machine: &clusterpb.Placed{Id: "mch_created", Name: "created"}}
	f.get = func(ctx context.Context, _ int) (*clusterpb.Placed, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c := newReviewClient(t, f, 40*time.Millisecond)
	start := time.Now()
	m, err := c.CreateMachine(context.Background(), MachineSpec{Start: MachineStart{DiskID: "dsk_1"}}, true)
	elapsed := time.Since(start)
	if status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("stalled initial Get returned after %s, want the 40ms wait bound", elapsed)
	}
	if m == nil || m.ID != "mch_created" {
		t.Fatalf("machine = %+v, want created machine retained on timeout", m)
	}
}

func TestWaitMachinePhaseTimeoutReturnsLastKnownMachine(t *testing.T) {
	f := &reviewFake{eventsStarted: make(chan struct{}, 1)}
	f.get = func(ctx context.Context, call int) (*clusterpb.Placed, error) {
		if call == 1 {
			return &clusterpb.Placed{Id: "mch_1", Name: "last-known", Phase: machinepb.Phase_PHASE_STOPPED}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c := newReviewClient(t, f, 40*time.Millisecond)
	m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	if status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
	if m == nil || m.ID != "mch_1" || m.Name != "last-known" || m.Phase != "stopped" {
		t.Fatalf("machine = %+v, want last-known machine retained on timeout", m)
	}
}

func TestWaitMachinePhaseCancelsEventFollower(t *testing.T) {
	f := &reviewFake{
		event:         machineEvent("mch_1"),
		eventsStarted: make(chan struct{}, 1),
		eventsDone:    make(chan struct{}, 1),
	}
	f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
		phase := machinepb.Phase_PHASE_STOPPED
		if call > 1 {
			phase = machinepb.Phase_PHASE_RUNNING
		}
		return &clusterpb.Placed{Id: "mch_1", Phase: phase}, nil
	}
	c := newReviewClient(t, f, time.Second)
	m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	if err != nil || m == nil || m.Phase != "running" {
		t.Fatalf("wait = %+v, %v, want running machine", m, err)
	}
	select {
	case <-f.eventsStarted:
	default:
		t.Fatal("event follower did not start")
	}
	select {
	case <-f.eventsDone:
	case <-time.After(time.Second):
		t.Fatal("event follower was still running after the wait returned")
	}
}

// A transient drop on the event stream must reopen with backoff and keep
// following, not hand the drop to the wait as a failure. Only a drop before
// any event (no replay cursor) or a non-transient error ends the follow.
func TestFollowMachineEventsReopensThroughRepeatedTransientDrops(t *testing.T) {
	f := &eventCARig{streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
	first := eventCAPhase("mch_1", 40)
	after := eventCAPhase("mch_1", 41)
	f.events = func(call int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
		switch call {
		case 1:
			if err := stream.Send(first); err != nil {
				return err
			}
			return status.Error(codes.Unavailable, "scripted drop 1")
		case 2:
			if err := stream.Send(after); err != nil {
				return err
			}
			return status.Error(codes.Unavailable, "scripted drop 2")
		default:
			<-stream.Context().Done()
			return nil
		}
	}
	f.get = func(context.Context, int) (*clusterpb.Placed, error) {
		return eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_STOPPED), nil
	}
	c := newEventCAClient(t, f, time.Second)
	follower, err := c.openMachineEvents(context.Background(), "mch_1")
	if err != nil {
		t.Fatalf("open event stream: %v", err)
	}
	defer follower.close()
	out := follower.events

	firstResult := eventCAReceive(t, out)
	if firstResult.err != nil || !eventCASameEvent(firstResult.event, first) {
		t.Fatalf("first event = %+v, %v, want the phase event", firstResult.event, firstResult.err)
	}
	// Two scripted transient drops in a row: the follower must recover and
	// deliver the event from the third stream instead of reporting an error.
	recovered := eventCAReceive(t, out)
	if recovered.err != nil || !eventCASameEvent(recovered.event, after) {
		t.Fatalf("event after two drops = %+v, %v, want delivery to continue", recovered.event, recovered.err)
	}
	follower.close()
	if closed := eventCAWaitClosed(t, out); len(closed) != 0 {
		t.Fatalf("follower reported %d results after recovery, want none", len(closed))
	}
}

func TestDialCachedCAContentChangesClientIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ca.pem")
	cfg := Config{Endpoint: "https://127.0.0.1:1", CACertFile: path, WaitTimeout: time.Second}
	writeReviewCA(t, path, 1)
	firstPEM, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read first CA: %v", err)
	}
	firstKey := cacheKey(cfg, firstPEM)
	first, err := DialCached(cfg)
	if err != nil {
		t.Fatalf("first DialCached: %v", err)
	}
	again, err := DialCached(cfg)
	if err != nil {
		t.Fatalf("same-content DialCached: %v", err)
	}
	if again != first {
		t.Fatal("unchanged CA content produced a different client")
	}

	writeReviewCA(t, path, 2)
	secondPEM, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rotated CA: %v", err)
	}
	secondKey := cacheKey(cfg, secondPEM)
	second, err := DialCached(cfg)
	if err != nil {
		t.Fatalf("rotated-content DialCached: %v", err)
	}
	if second == first {
		t.Fatal("different CA content at the same path reused the old client")
	}
	if firstKey == secondKey {
		t.Fatal("different CA content produced the same cache key")
	}
	t.Cleanup(func() {
		cacheMu.Lock()
		delete(cache, firstKey)
		delete(cache, secondKey)
		cacheMu.Unlock()
	})
}

func TestDialCachedPlaintextIgnoresCAFile(t *testing.T) {
	cfg := Config{Endpoint: "127.0.0.1:1", CACertFile: filepath.Join(t.TempDir(), "missing-ca.pem"), WaitTimeout: time.Second}
	key := cacheKey(cfg, nil)
	t.Cleanup(func() {
		cacheMu.Lock()
		delete(cache, key)
		cacheMu.Unlock()
	})
	reads := 0
	c, err := dialCached(cfg, func(string) ([]byte, error) {
		reads++
		return nil, errors.New("plaintext must not read the CA file")
	})
	if err != nil {
		t.Fatalf("plaintext DialCached with unreadable CA: %v", err)
	}
	if reads != 0 {
		t.Fatalf("CA reads = %d, want zero for plaintext", reads)
	}
	plaintext, ok := c.(interface{ Plaintext() bool })
	if !ok || !plaintext.Plaintext() {
		t.Fatal("plaintext endpoint did not produce a plaintext client")
	}
}

func writeReviewCA(t *testing.T, path string, serial int64) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "client cache test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	contents := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatalf("write CA certificate: %v", err)
	}
}
