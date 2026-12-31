// Package client is the provider's view of the virtax control API.
// Resources depend only on these types; grpc.go adapts them to the
// generated protobuf clients in internal/gen.
package client

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned (wrapped) when the API answers NOT_FOUND,
// e.g. a NoSuchMachine / NoSuchDisk failure detail. Read handlers use
// it to drop the resource from state instead of erroring.
var ErrNotFound = errors.New("not found")

// Described is what every virtax object carries. A nil Name, Labels or Tags
// leaves the cluster's value alone; a non-nil empty one clears it, which is
// how a plan that sets labels = {} or tags = [] reaches the server.
type Described struct {
	Name   *string
	Labels map[string]string
	Tags   []string
}

// Matching filters a list call by the fields every virtax object carries.
// Empty fields are not sent, so an empty Matching lists everything.
type Matching struct {
	Name   string
	Labels map[string]string
	Tags   []string
}

// Network is a network machines attach to. Range is the IPv4 block in CIDR
// form, or "" when the cluster picks addresses itself; the API never returns
// a range the cluster did not assign.
type Network struct {
	ID     string
	Name   string
	Labels map[string]string
	Tags   []string
	Range  string // "" when the cluster picks addresses itself
}

// Disk is a block device a machine boots from or attaches. Ready reports
// whether the cluster has finished preparing it; Failed, when non-empty, is
// why it can never become ready. The API never returns a secret or image
// content here, only metadata. Lost, from virtax rules 12, names the worker
// whose local store lost the disk's newest writes, "" while some worker
// holds them.
type Disk struct {
	ID           string
	Name         string
	Labels       map[string]string
	Tags         []string
	SizeBytes    uint64
	Ready        bool
	Failed       string     // why it can never become ready, "" while it can
	Architecture string     // "x86_64", "arm64", or "" when not said
	Pinned       bool       // the cluster is keeping it on workers
	Lost         string     // from rules 12: the worker whose local store lost the disk's newest writes, "" while it holds them
	Doubtful     string     // from rules 5: why what the disk holds cannot be vouched for, "" while it can; rules 13 put a doubtful disk to no new use
	ImageSays    *ImageSays // what the image it holds says its machine runs and reads
}

// ImageSays is what the OCI image a disk holds declares its machine should
// run and read: command, args, and environment. toDisk always sets it; an
// image the cluster has not inspected (or an EFI disk) yields empty fields,
// not a nil pointer. The cluster never reports which of these the
// configuration overrode; callers compare with Inside to tell.
type ImageSays struct {
	Command []string
	Args    []string
	Env     map[string]string
}

// DiskSource is exactly one of: empty disk of SizeBytes, OCI Image,
// raw image URL, or a CopyOf another disk.
type DiskSource struct {
	SizeBytes uint64
	Image     string
	URL       string
	CopyOf    string
}

// Machine is a microVM. Phase is stopped, running, paused, or hibernated;
// WantedPhase is the phase the cluster is moving it to. On is the worker node
// name, "" when unplaced. NetAddress and NetworkID describe the first net
// device and are "" when none is attached. FromPoint names the point a fork
// was captured from; the API clears it once the fork runs, so a reader cannot
// rely on it being present. Waiting, when non-empty, is why the machine is
// not running yet. The API never returns the machine's secret environment
// values here; those come through Inside with their values redacted.
type Machine struct {
	ID          string
	Name        string
	Labels      map[string]string
	Tags        []string
	Phase       string // stopped | running | paused | hibernated
	WantedPhase string
	CPUs        uint32
	MemoryBytes uint64
	MaxCPUs     uint32 // ceiling the machine can grow to, 0 when the cluster does not say
	MaxMemory   uint64
	Kind        string // oci | efi
	On          string // worker node name, "" when unplaced
	FromPoint   string
	Waiting     string // why it is not running yet, when the cluster says
	NetAddress  string // address of the first net device, when assigned
	// NetName is the name of the net device the fields above describe —
	// "net0" on every machine this provider makes (the name is also the
	// fallback when no device carries it). SetMachineEgress targets this
	// device by name, so an egress update lands on the one the read
	// modeled, not on whichever device iterates first.
	NetName    string // the main net device's name, "" when there is none
	BootDiskID string // disk of the first block device (boot disk)
	NetworkID  string // network of the first net device, when attached
	Egress     *Egress
	Inside     *Inside
	// ExtraBlocks names the block devices besides the boot disk's (by
	// device name), ExtraNets the net devices besides the first one. The
	// provider manages the boot disk and the first net device only; a
	// machine carrying more devices than that holds state this provider
	// will not touch, and readers surface it as a warning.
	ExtraBlocks []string
	ExtraNets   []string
}

// Inside is what a machine runs: its command and arguments, its environment
// (variables, secret variables and secret files) and the stores it draws more
// variables from. The cluster fills command, args and environment from the
// image when the configuration says nothing, and does not say which entries
// came from where, so a reader compares with the boot image's says
// (Disk.ImageSays) to tell the configuration's own values from the image's.
type Inside struct {
	Command []string
	Args    []string
	Env     map[string]EnvValue
	EnvFrom []string
	Files   []SecretFile
}

// Egress is what a net device may send out. A nil *Egress on read-back is the
// server's legacy Egress::Unsaid; the provider maps that stored policy to no
// egress. This is distinct from omitting a policy when creating a device.
type Egress struct {
	Everything *bool
	Rules      []EgressRule
}

// EgressRule is one egress rule: an action (allow or deny) applied to traffic
// toward an IPv4 block, for a protocol (tcp, udp, icmp, or "" for every
// protocol) and a set of ports. Rules are tried in order; traffic no rule
// matches is let out.
type EgressRule struct {
	Action   string // allow | deny
	To       string // IPv4 block
	Protocol string // tcp | udp | icmp, or "" when every protocol
	Ports    []PortOrRange
}

// PortOrRange is a single port (IsSpan false, Port set) or an inclusive span
// of ports (IsSpan true, From and To set). Exactly one form is set; the API
// never returns both.
type PortOrRange struct {
	Port   uint32
	From   uint32
	To     uint32
	IsSpan bool
}

// MachineStart is exactly one boot source: an OCI/EFI boot DiskID, or a
// PointID to fork (with DiskID the copied boot disk for the fork).
type MachineStart struct {
	DiskID  string
	EFI     bool
	PointID string
}

// MachineSpec is everything CreateMachine needs: how the machine boots (Start),
// its size and growth ceilings, its command/args/environment, its optional net
// device and egress policy, an optional worker pin, and its description.
// MaxCPUs and MaxMemory of 0 let the machine grow no further than CPUs and
// MemoryBytes. A nil Egress on create supplies no policy; the cluster's
// default for a new device applies. Read-back nil has legacy semantics instead.
type MachineSpec struct {
	Start       MachineStart
	CPUs        uint32
	MemoryBytes uint64
	MaxCPUs     uint32 // 0 lets the machine grow no further than CPUs
	MaxMemory   uint64 // 0 lets the machine grow no further than MemoryBytes
	Command     []string
	Args        []string
	Env         map[string]string
	// Environment is the full inside environment (literal and secret
	// variables, store-wide variables, secret files) sent in a direct OCI
	// create request. Secret references, not values, travel here.
	Environment *MachineEnvironment
	NetworkID   string  // optional net device on this network
	Egress      *Egress // optional create-time policy for net0; nil uses the cluster default
	On          string  // optional worker pin
	Described   Described
}

// Host is a DNS name routed to a machine port. Mode is http, tls, or pass.
// Ready reports whether the cluster considers the host fully ready (name
// resolves and, for tls, a certificate is issued); Resolves and Wakes report
// the individual conditions. The API never returns a host whose MachineID
// points at a machine the caller cannot see.
type Host struct {
	ID            string
	Hostname      string
	Name          string
	Labels        map[string]string
	Tags          []string
	Mode          string // http | tls | pass
	MachineID     string
	Port          uint32
	Ready         bool
	Resolves      bool
	Wakes         bool
	ProxyProtocol bool
}

// HostSpec is everything CreateHost needs: the hostname, mode, the machine
// and port to route to, whether the host wakes a hibernated machine, whether
// to send the proxy protocol header, and the description.
type HostSpec struct {
	Hostname      string
	Mode          string
	MachineID     string
	Port          uint32
	Wakes         bool
	ProxyProtocol bool
	Described     Described
}

type Point struct {
	ID          string
	Of          string // machine it was captured from
	Name        string
	Labels      map[string]string
	Tags        []string
	Ready       bool
	Failed      string
	Doubtful    string // from rules 5: why what the point holds cannot be vouched for, "" while it can; rules 13 put a doubtful point to no new use
	Pinned      bool   // the cluster is keeping it on workers
	Kind        string
	CPUs        uint32
	MemoryBytes uint64
	Inside      *Inside // captured configuration inherited by a fork
	// Disks is the point's own disks by device name ("boot" first in the
	// API's answer): frozen copies no machine writes, from which a fork's
	// blocks are copied. From 0.1.22 a fork's block must descend from the
	// point's disk of that name, so a fork recipe needs these ids.
	Disks map[string]string
}

// PortTarget is the machine net port a public port or host routes to:
// a machine, a named net device on it, and a port.
type PortTarget struct {
	MachineID string
	Net       string
	Port      uint32
}

// PublicPort is a public port allocated from a cluster range and routed to a
// machine net port. Target is nil when the port is allocated but not yet
// routed anywhere. From lists the source blocks allowed to connect; an empty
// list allows every source. The API never returns a port outside the range it
// was allocated from.
type PublicPort struct {
	ID       string
	Range    string
	Address  string
	Port     uint32
	Protocol string // tcp | udp
	Target   *PortTarget
	From     []string
	Name     string
	Labels   map[string]string
	Tags     []string
}

// PublicPortSpec is everything AllocatePort needs: the range to allocate
// from, the protocol, an optional specific address and port (Port 0 lets the
// cluster pick a free one), the target to route to, the allowed sources, and
// the description.
type PublicPortSpec struct {
	Range     string
	Protocol  string
	Address   string
	Port      uint32 // 0 lets the cluster pick a free one
	Target    *PortTarget
	From      []string
	Described Described
}

// SecretStore is a named store of secret values. The cluster never returns a
// secret's value, only when it was set and what refers to it.
type SecretStore struct {
	ID      string
	Name    string
	Labels  map[string]string
	Tags    []string
	Secrets []string // names of the secrets in the store
}

// SecretRef names one secret in a store: STORE/NAME.
type SecretRef struct {
	Store string
	Name  string
}

// RegistryCredential is a sign-in for a registry of private images. The
// password is never returned: Password points at the secret that holds it.
type RegistryCredential struct {
	ID       string
	Registry string
	Username string
	Password SecretRef // zero when the cluster reports no secret
	Name     string
	Labels   map[string]string
	Tags     []string
}

// SSHKey is a public key that may sign in at an SSH gateway.
type SSHKey struct {
	ID          string
	Gateway     string
	Key         string
	Fingerprint string
	Users       []string
	Name        string
}

// MachineEnvironment is a machine's variables and secret files: literal or
// secret values in env, whole stores in env_from, and secrets as files.
type MachineEnvironment struct {
	Env     map[string]EnvValue
	EnvFrom []string
	Files   []SecretFile
}

// EnvValue is a literal value or a reference to a secret.
type EnvValue struct {
	Value  string
	Secret *SecretRef
}

// SecretFile mounts a secret as a file inside the machine.
type SecretFile struct {
	Path   string
	Secret SecretRef
	Mode   string // octal such as "0400", or "" for the cluster's default
	User   string // user that may read it, or "" for the cluster's default
}

// Client is every control-API call the provider makes. Create-style
// calls wait: disks/points/hosts through their Ready RPC, machines by
// following the cluster event stream until the phase arrives, with a
// periodic Get as fallback.
type Client interface {
	CreateNetwork(ctx context.Context, rangeCIDR string, d Described) (*Network, error)
	GetNetwork(ctx context.Context, id string) (*Network, error)
	ListNetworks(ctx context.Context, matching *Matching) ([]*Network, error)
	UpdateNetwork(ctx context.Context, id string, d Described) (*Network, error)
	RemoveNetwork(ctx context.Context, id string) error

	CreateDisk(ctx context.Context, src DiskSource, d Described) (*Disk, error)
	GetDisk(ctx context.Context, id string) (*Disk, error)
	ListDisks(ctx context.Context, matching *Matching) ([]*Disk, error)
	UpdateDisk(ctx context.Context, id string, d Described) (*Disk, error)
	GrowDisk(ctx context.Context, id string, sizeBytes uint64) (*Disk, error)
	PinDisk(ctx context.Context, id string, on []string) (*Disk, error)
	UnpinDisk(ctx context.Context, id string) (*Disk, error)
	RemoveDisk(ctx context.Context, id string) error

	CreateMachine(ctx context.Context, spec MachineSpec, waitRunning bool) (*Machine, error)
	GetMachine(ctx context.Context, id string) (*Machine, error)
	ListMachines(ctx context.Context, matching *Matching) ([]*Machine, error)
	UpdateMachine(ctx context.Context, id string, d Described) (*Machine, error)
	SetMachineEgress(ctx context.Context, id, netName string, egress *Egress) (*Machine, error)
	ResizeMachine(ctx context.Context, id string, cpus uint32, memoryBytes uint64) (*Machine, error)
	WaitMachinePhase(ctx context.Context, id, phase string) (*Machine, error)
	StartMachine(ctx context.Context, id string) (*Machine, error)
	StopMachine(ctx context.Context, id string, force bool) (*Machine, error)
	PauseMachine(ctx context.Context, id string) (*Machine, error)
	HibernateMachine(ctx context.Context, id string) (*Machine, error)
	ResumeMachine(ctx context.Context, id string) (*Machine, error)
	WakeMachine(ctx context.Context, id string) (*Machine, error)
	RemoveMachine(ctx context.Context, id string) error

	CreateHost(ctx context.Context, spec HostSpec) (*Host, error)
	GetHost(ctx context.Context, id string) (*Host, error)
	ListHosts(ctx context.Context, matching *Matching) ([]*Host, error)
	UpdateHost(ctx context.Context, id string, d Described) (*Host, error)
	PointHost(ctx context.Context, id, machineID string, port uint32) (*Host, error)
	DetachHost(ctx context.Context, id string) (*Host, error)
	SetHostProxyProtocol(ctx context.Context, id string, on bool) (*Host, error)
	RemoveHost(ctx context.Context, id string) error

	CapturePoint(ctx context.Context, machineID string, d Described) (*Point, error)
	GetPoint(ctx context.Context, id string) (*Point, error)
	ListPoints(ctx context.Context, matching *Matching) ([]*Point, error)
	UpdatePoint(ctx context.Context, id string, d Described) (*Point, error)
	PinPoint(ctx context.Context, id string, on []string) (*Point, error)
	UnpinPoint(ctx context.Context, id string) (*Point, error)
	RemovePoint(ctx context.Context, id string) error

	AllocatePort(ctx context.Context, spec PublicPortSpec) (*PublicPort, error)
	GetPort(ctx context.Context, id string) (*PublicPort, error)
	ListPorts(ctx context.Context, matching *Matching) ([]*PublicPort, error)
	UpdatePort(ctx context.Context, id string, d Described) (*PublicPort, error)
	PointPort(ctx context.Context, id string, target *PortTarget) (*PublicPort, error)
	AllowPort(ctx context.Context, id string, from []string) (*PublicPort, error)
	ReleasePort(ctx context.Context, id string) error

	CreateSecretStore(ctx context.Context, d Described, secrets map[string][]byte) (*SecretStore, error)
	GetSecretStore(ctx context.Context, id string) (*SecretStore, error)
	UpdateSecretStore(ctx context.Context, id string, d Described) (*SecretStore, error)
	SetAllSecrets(ctx context.Context, store string, secrets map[string][]byte) (*SecretStore, error)
	RemoveSecretStore(ctx context.Context, id string) error

	CreateRegistryCredential(ctx context.Context, registry, username string, password SecretRef, d Described) (*RegistryCredential, error)
	GetRegistryCredential(ctx context.Context, id string) (*RegistryCredential, error)
	ListRegistryCredentials(ctx context.Context, matching *Matching) ([]*RegistryCredential, error)
	UpdateRegistryCredential(ctx context.Context, id string, username *string, password *SecretRef, d Described) (*RegistryCredential, error)
	RemoveRegistryCredential(ctx context.Context, id string) error

	AuthorizeSSHKey(ctx context.Context, gateway, key string, users []string, d Described) (*SSHKey, error)
	GetSSHKey(ctx context.Context, gateway, idOrKey string) ([]*SSHKey, error)
	FindSSHKey(ctx context.Context, id string) (*SSHKey, error)
	RevokeSSHKey(ctx context.Context, gateway, keyID string) error
	SetMachineEnvironment(ctx context.Context, id string, env MachineEnvironment) (*Machine, error)

	// ExecMachine runs one command inside a machine over the inside Exec
	// stream, feeding stdin and collecting output until the command exits.
	ExecMachine(ctx context.Context, machineID string, command []string, stdin []byte, timeout time.Duration) (ExecResult, error)

	// Plaintext reports whether the endpoint is not https:// (unencrypted).
	Plaintext() bool

	// ClusterVersion asks the cluster for its build and rule version. It
	// grounds Configure: the provider learns who it talks to before the
	// first resource call, and can warn on a build older than what it was
	// verified against.
	ClusterVersion(ctx context.Context) (*ClusterVersion, error)
}

// ClusterVersion is the cluster's answer to Version: the build string
// ("0.1.29"), the rules the cluster applies changes by, and, while some
// node holds a raise back, that raise.
type ClusterVersion struct {
	Build     string
	Rules     uint32
	Differing []string
	Raising   bool // some node's build applies newer rules than the agreed ones
}
