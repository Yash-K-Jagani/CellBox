package osbox

import (
	"encoding/json"
	"sort"
)

// DefaultDeniedSyscalls lists high-risk Linux syscalls blocked by CellBox's strict seccomp profile.
var DefaultDeniedSyscalls = []string{
	"bpf",
	"init_module",
	"finit_module",
	"delete_module",
	"kexec_load",
	"kexec_file_load",
	"mount",
	"umount2",
	"pivot_root",
	"ptrace",
	"reboot",
	"swapon",
	"swapoff",
	"userfaultfd",
	"io_uring_setup",
	"setns",
	"unshare",
	"perf_event_open",
}

// SeccompProfile represents an OCI-compatible Linux seccomp-bpf JSON policy.
type SeccompProfile struct {
	DefaultAction string        `json:"defaultAction"`
	Architectures []string      `json:"architectures"`
	Syscalls      []SeccompRule `json:"syscalls"`
}

// SeccompRule defines a syscall action rule.
type SeccompRule struct {
	Names  []string `json:"names"`
	Action string   `json:"action"`
}

// DefaultSeccompProfile returns a hardened OCI seccomp profile blocking dangerous kernel syscalls.
func DefaultSeccompProfile() SeccompProfile {
	denied := append([]string(nil), DefaultDeniedSyscalls...)
	sort.Strings(denied)
	return SeccompProfile{
		DefaultAction: "SCMP_ACT_ALLOW",
		Architectures: []string{"SCMP_ARCH_X86_64", "SCMP_ARCH_AARCH64"},
		Syscalls: []SeccompRule{
			{
				Names:  denied,
				Action: "SCMP_ACT_ERRNO",
			},
		},
	}
}

// DefaultSeccompJSON serializes DefaultSeccompProfile to formatted JSON.
func DefaultSeccompJSON() ([]byte, error) {
	return json.MarshalIndent(DefaultSeccompProfile(), "", "  ")
}
