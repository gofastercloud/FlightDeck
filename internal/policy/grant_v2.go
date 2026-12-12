package policy

import (
	"fmt"
	"slices"
	"strings"
)

const (
	// WorktreeGrantVersion2 is the v2 capability manifest schema version
	// aligned with RFC 8707 (aud), RFC 9396 (rich authorisation), and RFC 8693 (act).
	WorktreeGrantVersion2 = 2

	NetworkPolicyNone      = "none"
	NetworkPolicyLoopback  = "loopback"
	NetworkPolicyAllowlist = "allowlist"

	SyscallProfileStrict  = "strict"
	SyscallProfileBuilder = "builder"
	SyscallProfileNetwork = "network"
)

// ActorClaim represents an RFC 8693 nested delegation actor chain.
type ActorClaim struct {
	Sub  string      `json:"sub"`
	Role string      `json:"role,omitempty"`
	Act  *ActorClaim `json:"act,omitempty"`
}

// NewActorChain constructs a nested RFC 8693 actor chain from outermost
// (closest to the leaf agent) to innermost (closest to the human principal).
func NewActorChain(entries ...ActorClaim) *ActorClaim {
	var head *ActorClaim
	for i := len(entries) - 1; i >= 0; i-- {
		c := entries[i]
		c.Act = head
		copyC := c
		head = &copyC
	}
	return head
}

// NormaliseGrantV2Defaults ensures a v2 WorktreeGrant has Version=2 and
// sensible default network and syscall policies when omitted.
func NormaliseGrantV2Defaults(g WorktreeGrant) WorktreeGrant {
	g.Version = WorktreeGrantVersion2
	if strings.TrimSpace(g.NetworkPolicy) == "" {
		g.NetworkPolicy = NetworkPolicyLoopback
	}
	if strings.TrimSpace(g.SyscallProfile) == "" {
		g.SyscallProfile = SyscallProfileBuilder
	}
	return g
}

func validateGrantV2Fields(g WorktreeGrant) error {
	if np := strings.TrimSpace(g.NetworkPolicy); np != "" {
		if !slices.Contains([]string{NetworkPolicyNone, NetworkPolicyLoopback, NetworkPolicyAllowlist}, np) {
			return fmt.Errorf("invalid grant network_policy %q", g.NetworkPolicy)
		}
		if np == NetworkPolicyAllowlist && len(g.EgressAllowlist) == 0 {
			return fmt.Errorf("grant network_policy %q requires a non-empty egress_allowlist", np)
		}
	}
	if sp := strings.TrimSpace(g.SyscallProfile); sp != "" {
		if !slices.Contains([]string{SyscallProfileStrict, SyscallProfileBuilder, SyscallProfileNetwork}, sp) {
			return fmt.Errorf("invalid grant syscall_profile %q", g.SyscallProfile)
		}
	}
	if err := validateActorClaim(g.Act, 0); err != nil {
		return err
	}
	return nil
}

func validateActorClaim(act *ActorClaim, depth int) error {
	if act == nil {
		return nil
	}
	if depth > 16 {
		return fmt.Errorf("grant actor chain exceeds maximum depth")
	}
	if strings.TrimSpace(act.Sub) == "" {
		return fmt.Errorf("grant act.sub is required")
	}
	return validateActorClaim(act.Act, depth+1)
}
