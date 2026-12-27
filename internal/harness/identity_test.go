package harness

import (
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
)

const (
	identityConv         = "1208f8ee-309e-4f0b-bf0c-6a0aa1262060"
	identityConvID       = "1208f8ee"
	identityCodex        = "01a22336-0000-7000-8000-969a76713fa4"
	identityCodexID      = "76713fa4"
	identityCodexChildID = "abcdef12"
)

func TestIdentityWhoami(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     []string
		want    addr.Address
		wantErr string
	}{
		{
			name:    "nothing names an Agent",
			env:     []string{"HOME=/tmp"},
			wantErr: "cannot tell which agent this is",
		},
		{
			name: "launcher address with no marker",
			env:  []string{"RECADO_ADDR=worker"},
			want: addr.Local("worker"),
		},
		{
			name:    "marker alone names no Agent",
			env:     []string{"RECADO_HARNESS=pi"},
			wantErr: "cannot tell which agent this is",
		},
		{
			name: "own marker keeps the bare launcher address",
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=worker"},
			want: addr.Local("worker"),
		},
		{
			name: "own marker keeps the full launcher address",
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=recado://local/sub-7"},
			want: addr.Local("sub-7"),
		},
		{
			name: "another marker still leaves the launcher address standing",
			env:  []string{"RECADO_HARNESS=claude", "RECADO_ADDR=worker"},
			want: addr.Local("worker"),
		},
		{
			name: "launcher address beats no marker's own native session",
			env:  []string{"RECADO_ADDR=subagent-1", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local("subagent-1"),
		},
		{
			name: "native session beats an inherited address under another marker",
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=pi-manager", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name: "malformed inherited address is ignored when another harness sees the session",
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=Nope!", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name: "remote inherited address is ignored when another harness sees the session",
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=rpi/pi-manager", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name:    "malformed address fails when nothing else names an Agent",
			env:     []string{"RECADO_ADDR=Nope!"},
			wantErr: "RECADO_ADDR:",
		},
		{
			name: "own marker's agy session ignores a malformed inherited address",
			env:  []string{"RECADO_HARNESS=agy", "RECADO_ADDR=Nope!", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name: "own marker's agy session ignores an inherited address",
			env:  []string{"RECADO_HARNESS=agy", "RECADO_ADDR=worker", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name: "own marker's codex session ignores an inherited address",
			env:  []string{"RECADO_HARNESS=codex", "RECADO_ADDR=worker", "CODEX_THREAD_ID=" + identityCodex},
			want: addr.Local(identityCodexID),
		},
		{
			name: "own marker's agy session without its signal keeps the launcher address",
			env:  []string{"RECADO_HARNESS=agy", "RECADO_ADDR=worker"},
			want: addr.Local("worker"),
		},
		{
			name: "own marker's codex session without its signal keeps the launcher address",
			env:  []string{"RECADO_HARNESS=codex", "RECADO_ADDR=worker"},
			want: addr.Local("worker"),
		},
		{
			name:    "malformed address still fails beside a codex marker without its signal",
			env:     []string{"RECADO_HARNESS=codex", "RECADO_ADDR=Nope!"},
			wantErr: "RECADO_ADDR:",
		},
		{
			name: "remote address stands when nothing else names an Agent",
			env:  []string{"RECADO_ADDR=rpi/worker"},
			want: addr.Address{Machine: "rpi", Agent: "worker"},
		},
		{
			name: "own claude marker keeps a remote launcher address intact",
			env:  []string{"RECADO_HARNESS=claude", "RECADO_ADDR=recado://remote/agent"},
			want: addr.Address{Machine: "remote", Agent: "agent"},
		},
		{
			name: "own marker's native session names the Agent without an address",
			env:  []string{"RECADO_HARNESS=agy", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name: "native session names the Agent without a marker",
			env:  []string{"ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: addr.Local(identityConvID),
		},
		{
			name: "codex native session names the Agent",
			env:  []string{"CODEX_THREAD_ID=" + identityCodex},
			want: addr.Local(identityCodexID),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (Identity{
				Harnesses: Default(),
				Env:       tc.env,
				start:     400,
				processes: func() map[int]process { return nil },
			}).Whoami()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Whoami(%v) error = %v, want it to contain %q", tc.env, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("Whoami(%v) = %v, %v; want %v", tc.env, got, err, tc.want)
			}
		})
	}
}

func TestIdentityLaunchedBy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      []string
		launched bool
		want     string
	}{
		{"no manager records nothing", []string{"RECADO_ADDR=worker"}, false, ""},
		{"manager without an address records nothing", []string{"RECADO_MANAGER=recado://local/manager"}, false, ""},
		{"empty address records nothing", []string{"RECADO_ADDR=", "RECADO_MANAGER=recado://local/manager"}, false, ""},
		{"a launched shim without an address records nothing", []string{"RECADO_HARNESS=pi", "RECADO_ADDR=", "RECADO_MANAGER=recado://local/manager"}, true, ""},
		{"launcher pair records the manager", []string{"RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager"}, false, "recado://local/manager"},
		{"an inherited harness marker is not a launch", []string{"RECADO_HARNESS=claude", "RECADO_ADDR=parent", "RECADO_MANAGER=recado://local/manager"}, false, ""},
		{"a shim says its session was launched", []string{"RECADO_HARNESS=pi", "RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager"}, true, "recado://local/manager"},
		{"a shim without the signal is nested", []string{"RECADO_HARNESS=pi", "RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager"}, false, ""},
		{"empty manager records nothing", []string{"RECADO_ADDR=worker", "RECADO_MANAGER="}, false, ""},
		{"a hook started from inside a codex session records no creator", []string{"RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager", "CODEX_THREAD_ID=" + identityCodex}, false, ""},
		{"a settings harness hook with a codex variable records no creator even when launched", []string{"RECADO_HARNESS=claude", "RECADO_ADDR=parent", "RECADO_MANAGER=recado://local/manager", "CODEX_SESSION_ID=" + identityCodex}, true, ""},
		{"whitespace CODEX_THREAD_ID still records the manager", []string{"RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager", "CODEX_THREAD_ID=   "}, false, "recado://local/manager"},
		{"whitespace CODEX_SESSION_ID still records the manager", []string{"RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager", "CODEX_SESSION_ID=   "}, false, "recado://local/manager"},
		{"non-blank invalid CODEX_THREAD_ID still counts as set", []string{"RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager", "CODEX_THREAD_ID=!!!"}, false, ""},
		{"non-blank invalid CODEX_SESSION_ID still counts as set", []string{"RECADO_ADDR=worker", "RECADO_MANAGER=recado://local/manager", "CODEX_SESSION_ID=!!!"}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := (Identity{Harnesses: Default(), Env: tc.env}).LaunchedBy(tc.launched)
			if got != tc.want {
				t.Errorf("LaunchedBy = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIdentityHookAgent(t *testing.T) {
	agy, _ := Default().Lookup("agy")
	claude, _ := Default().Lookup("claude")
	codex, _ := Default().Lookup("codex")
	pi, _ := Default().Lookup("pi")
	fake := &Fake{Dir: t.TempDir()}

	for _, tc := range []struct {
		name     string
		h        Harness
		env      []string
		fallback string
		want     string
		wantErr  string
	}{
		{
			name: "own marker keeps the bare launcher address",
			h:    pi,
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=worker"},
			want: "worker",
		},
		{
			name: "own marker keeps the full launcher address",
			h:    pi,
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=recado://local/sub-7"},
			want: "sub-7",
		},
		{
			name: "no marker launcher address names the Agent",
			h:    pi,
			env:  []string{"RECADO_ADDR=worker"},
			want: "worker",
		},
		{
			name:    "own marker rejects a remote launcher address",
			h:       pi,
			env:     []string{"RECADO_HARNESS=pi", "RECADO_ADDR=rpi/worker"},
			wantErr: "recado://rpi/worker: machines not supported yet",
		},
		{
			name:    "no marker rejects a remote launcher address",
			h:       pi,
			env:     []string{"RECADO_ADDR=rpi/worker"},
			wantErr: "recado://rpi/worker: machines not supported yet",
		},
		{
			name:     "own marker fails on a malformed address before using the payload",
			h:        pi,
			env:      []string{"RECADO_HARNESS=pi", "RECADO_ADDR=Nope!"},
			fallback: "abcd1234",
			wantErr:  "RECADO_ADDR:",
		},
		{
			name:     "no marker fails on a malformed address before using the payload",
			h:        agy,
			env:      []string{"RECADO_ADDR=Nope!", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			fallback: "abcd1234",
			wantErr:  "RECADO_ADDR:",
		},
		{
			name:     "foreign marker ignores the launcher address and uses the payload",
			h:        claude,
			env:      []string{"RECADO_HARNESS=pi", "RECADO_ADDR=pi-manager"},
			fallback: "abcd1234",
			want:     "abcd1234",
		},
		{
			name: "foreign marker ignores a malformed address and uses its native session",
			h:    agy,
			env: []string{
				"RECADO_HARNESS=pi", "RECADO_ADDR=Nope!",
				"ANTIGRAVITY_CONVERSATION_ID=" + identityConv,
			},
			want: identityConvID,
		},
		{
			name: "foreign marker ignores a remote address and uses its native session",
			h:    agy,
			env: []string{
				"RECADO_HARNESS=pi", "RECADO_ADDR=rpi/worker",
				"ANTIGRAVITY_CONVERSATION_ID=" + identityConv,
			},
			want: identityConvID,
		},
		{
			name:     "foreign marker prefers its native session over the payload",
			h:        agy,
			env:      []string{"RECADO_HARNESS=pi", "RECADO_ADDR=pi-manager", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			fallback: "ffffffff",
			want:     identityConvID,
		},
		{
			name: "own marker pair is inherited, so agy uses its native session",
			h:    agy,
			env: []string{
				"RECADO_HARNESS=agy", "RECADO_ADDR=subagent-1",
				"ANTIGRAVITY_CONVERSATION_ID=" + identityConv,
			},
			want: identityConvID,
		},
		{
			name:     "own marker pair is inherited, so claude uses the payload",
			h:        claude,
			env:      []string{"RECADO_HARNESS=claude", "RECADO_ADDR=parent"},
			fallback: "abcd1234",
			want:     "abcd1234",
		},
		{
			name: "launcher address overrides the native session without a marker",
			h:    agy,
			env: []string{
				"RECADO_ADDR=subagent-1",
				"ANTIGRAVITY_CONVERSATION_ID=" + identityConv,
			},
			want: "subagent-1",
		},
		{
			name:     "launcher address is not claude's when a codex variable names the outer session",
			h:        claude,
			env:      []string{"RECADO_ADDR=parent", "CODEX_THREAD_ID=" + identityCodex},
			fallback: "abcd1234",
			want:     "abcd1234",
		},
		{
			name: "launcher address is not agy's when a codex variable names the outer session",
			h:    agy,
			env: []string{
				"RECADO_ADDR=parent", "CODEX_SESSION_ID=" + identityCodex,
				"ANTIGRAVITY_CONVERSATION_ID=" + identityConv,
			},
			want: identityConvID,
		},
		{
			name:     "codex variable ignores a malformed inherited address for claude",
			h:        claude,
			env:      []string{"RECADO_ADDR=Nope!", "CODEX_THREAD_ID=" + identityCodex},
			fallback: "abcd1234",
			want:     "abcd1234",
		},
		{
			name: "native agy session names the Agent",
			h:    agy,
			env:  []string{"ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: identityConvID,
		},
		{
			name: "foreign marker ignores the inherited codex thread and uses the payload",
			h:    codex,
			env: []string{
				"RECADO_HARNESS=pi", "RECADO_ADDR=parent",
				"CODEX_THREAD_ID=" + identityCodex,
				"CODEX_SESSION_ID=01a2231d-2d78-7922-9df2-27c155547f35",
			},
			fallback: identityCodexChildID,
			want:     identityCodexChildID,
		},
		{
			name: "own marker pair is inherited, so codex uses the payload not the codex thread",
			h:    codex,
			env: []string{
				"RECADO_HARNESS=codex", "RECADO_ADDR=worker",
				"CODEX_THREAD_ID=" + identityCodex,
			},
			fallback: identityCodexChildID,
			want:     identityCodexChildID,
		},
		{
			name: "launcher address still names codex without the codex variables",
			h:    codex,
			env:  []string{"RECADO_ADDR=worker"},
			want: "worker",
		},
		{
			name: "whitespace CODEX_THREAD_ID leaves a settings hook the launcher address",
			h:    agy,
			env:  []string{"RECADO_ADDR=launched-sub", "CODEX_THREAD_ID=   "},
			want: "launched-sub",
		},
		{
			name: "whitespace CODEX_SESSION_ID leaves a settings hook the launcher address",
			h:    agy,
			env:  []string{"RECADO_ADDR=launched-sub", "CODEX_SESSION_ID=   "},
			want: "launched-sub",
		},
		{
			name: "whitespace CODEX_THREAD_ID leaves a codex hook the launcher address",
			h:    codex,
			env:  []string{"RECADO_ADDR=worker", "CODEX_THREAD_ID=   "},
			want: "worker",
		},
		{
			name: "whitespace CODEX_SESSION_ID leaves a codex hook the launcher address",
			h:    codex,
			env:  []string{"RECADO_ADDR=worker", "CODEX_SESSION_ID=   "},
			want: "worker",
		},
		{
			name: "valid CODEX_SESSION_ID still counts when CODEX_THREAD_ID is blank",
			h:    codex,
			env: []string{
				"RECADO_ADDR=worker", "CODEX_THREAD_ID=   ",
				"CODEX_SESSION_ID=01a2231d-2d78-7922-9df2-27c155547f35",
			},
			fallback: identityCodexChildID,
			want:     identityCodexChildID,
		},
		{
			name:     "invalid non-blank CODEX_THREAD_ID still makes a codex hook nested",
			h:        codex,
			env:      []string{"RECADO_ADDR=worker", "CODEX_THREAD_ID=!!!"},
			fallback: identityCodexChildID,
			want:     identityCodexChildID,
		},
		{
			name:     "nested codex hook ignores the launcher address and uses the payload",
			h:        codex,
			env:      []string{"RECADO_ADDR=worker", "CODEX_THREAD_ID=" + identityCodex},
			fallback: identityCodexChildID,
			want:     identityCodexChildID,
		},
		{
			name:     "nested codex hook uses the payload with only the codex session variable",
			h:        codex,
			env:      []string{"RECADO_ADDR=worker", "CODEX_SESSION_ID=01a2231d-2d78-7922-9df2-27c155547f35"},
			fallback: identityCodexChildID,
			want:     identityCodexChildID,
		},
		{
			name:    "nested codex hook with no payload fails rather than using the parent id",
			h:       codex,
			env:     []string{"RECADO_ADDR=worker", "CODEX_THREAD_ID=" + identityCodex},
			wantErr: "harness codex did not report an agent id",
		},
		{
			name:     "payload names the Agent when nothing else does",
			h:        claude,
			env:      []string{"HOME=/tmp"},
			fallback: "abcd1234",
			want:     "abcd1234",
		},
		{
			name:    "no harness id and no payload fails",
			h:       pi,
			env:     []string{"HOME=/tmp"},
			wantErr: "harness pi did not report an agent id; set RECADO_ADDR",
		},
		{
			name:     "bad payload id fails",
			h:        claude,
			env:      []string{"HOME=/tmp"},
			fallback: "Bad!",
			wantErr:  `harness claude detected a bad agent id "Bad!"`,
		},
		{
			name:     "bad native id fails before the payload",
			h:        fake,
			env:      []string{"FAKE_AGENT_ID=Bad!"},
			fallback: "abcd1234",
			wantErr:  `harness fake detected a bad agent id "Bad!"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (Identity{Harnesses: Default(), Env: tc.env}).HookAgent(tc.h, tc.fallback)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("HookAgent(%s, %q) error = %v, want it to contain %q", tc.h.Name(), tc.fallback, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("HookAgent(%s, %q) = %q, %v; want %q", tc.h.Name(), tc.fallback, got, err, tc.want)
			}
		})
	}
}

func TestIdentityCaptureAgent(t *testing.T) {
	agy, _ := Default().Lookup("agy")
	pi, _ := Default().Lookup("pi")
	fake := &Fake{Dir: t.TempDir()}

	for _, tc := range []struct {
		name string
		h    Harness
		env  []string
		want string
		ok   bool
	}{
		{
			name: "launcher address with no marker",
			h:    agy,
			env:  []string{"RECADO_ADDR=subagent-1", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: "subagent-1",
			ok:   true,
		},
		{
			name: "launcher address with own marker",
			h:    agy,
			env:  []string{"RECADO_HARNESS=agy", "RECADO_ADDR=subagent-1", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: "subagent-1",
			ok:   true,
		},
		{
			name: "foreign marker ignores the launcher address",
			h:    agy,
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=pi-worker", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: identityConvID,
			ok:   true,
		},
		{
			name: "malformed address is ignored for the native session",
			h:    agy,
			env:  []string{"RECADO_HARNESS=agy", "RECADO_ADDR=Nope!", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: identityConvID,
			ok:   true,
		},
		{
			name: "malformed address without a native session names no Agent",
			h:    pi,
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=Nope!"},
		},
		{
			name: "remote address is ignored for the native session",
			h:    agy,
			env:  []string{"RECADO_HARNESS=agy", "RECADO_ADDR=rpi/worker", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: identityConvID,
			ok:   true,
		},
		{
			name: "foreign marker with no native session names no Agent",
			h:    pi,
			env:  []string{"RECADO_HARNESS=claude", "RECADO_ADDR=worker"},
		},
		{
			name: "native session alone names the Agent",
			h:    agy,
			env:  []string{"ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			want: identityConvID,
			ok:   true,
		},
		{
			name: "nothing names an Agent",
			h:    agy,
			env:  []string{"HOME=/tmp"},
		},
		{
			name: "address names the Agent for a harness without a native signal",
			h:    pi,
			env:  []string{"RECADO_HARNESS=pi", "RECADO_ADDR=worker"},
			want: "worker",
			ok:   true,
		},
		{
			name: "bad native id names no Agent",
			h:    fake,
			env:  []string{"FAKE_AGENT_ID=Bad!"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := (Identity{Harnesses: Default(), Env: tc.env}).CaptureAgent(tc.h)
			if got != tc.want || ok != tc.ok {
				t.Errorf("CaptureAgent(%s) = %q, %v; want %q, %v", tc.h.Name(), got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestIdentityWhoamiFindsTheFakeNativeSignal(t *testing.T) {
	echo := &Fake{Dir: t.TempDir()}
	got, err := (Identity{Harnesses: Set{echo}, Env: []string{"FAKE_AGENT_ID=sub-1"}}).Whoami()
	if err != nil || got != addr.Local("sub-1") {
		t.Errorf("Whoami(fake env) = %v, %v; want recado://local/sub-1", got, err)
	}
}

func TestIdentityWhoamiPrefersTheInnermostHarness(t *testing.T) {
	both := []string{
		"ANTIGRAVITY_CONVERSATION_ID=11111111-1111-1111-1111-111111111111",
		"CODEX_THREAD_ID=" + identityCodex,
	}

	for _, tc := range []struct {
		name   string
		chain  map[int]process
		marker string
		want   string
	}{
		{
			name:  "codex inside agy keeps the codex id",
			chain: ancestorChain("recado", "sh", "codex", "agy"),
			want:  identityCodexID,
		},
		{
			name:  "agy inside codex keeps the agy id",
			chain: ancestorChain("recado", "sh", "agy", "codex"),
			want:  "11111111",
		},
		{
			name:  "no harness ancestor falls back to Default order",
			chain: ancestorChain("recado", "sh", "launchd"),
			want:  "11111111",
		},
		{
			name:   "the chain decides for the environment marker's harness too",
			chain:  ancestorChain("recado", "sh", "codex", "launchd"),
			marker: "codex",
			want:   identityCodexID,
		},
		{
			name:   "the chain can choose the native harness over the environment marker's harness",
			chain:  ancestorChain("recado", "sh", "agy", "codex"),
			marker: "codex",
			want:   "11111111",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := append([]string{}, both...)
			if tc.marker != "" {
				env = append(env, "RECADO_HARNESS="+tc.marker)
			}
			ps := 0
			got, err := (Identity{
				Harnesses: Default(),
				Env:       env,
				start:     400,
				processes: func() map[int]process {
					ps++
					return tc.chain
				},
			}).Whoami()
			if err != nil || got != addr.Local(tc.want) {
				t.Fatalf("Whoami(%v) = %v, %v; want recado://local/%s", env, got, err, tc.want)
			}
			if ps > 1 {
				t.Errorf("detecting read the process table %d times; want at most one", ps)
			}
		})
	}
}

func TestIdentityWhoamiIsStableAcrossTheRecadoChildStep(t *testing.T) {
	env := []string{
		"ANTIGRAVITY_CONVERSATION_ID=11111111-1111-1111-1111-111111111111",
		"CODEX_THREAD_ID=" + identityCodex,
	}
	for _, tc := range []struct {
		name  string
		chain map[int]process
		want  string
	}{
		{"codex innermost behind a recado child", ancestorChain("recado", "sh", "codex", "agy"), identityCodexID},
		{"codex innermost in process", ancestorChain("sh", "codex", "agy"), identityCodexID},
		{"agy innermost behind a recado child", ancestorChain("recado", "sh", "agy", "codex"), "11111111"},
		{"agy innermost in process", ancestorChain("sh", "agy", "codex"), "11111111"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (Identity{
				Harnesses: Default(),
				Env:       env,
				start:     400,
				processes: func() map[int]process { return tc.chain },
			}).Whoami()
			if err != nil || got != addr.Local(tc.want) {
				t.Fatalf("Whoami(%v) = %v, %v; want recado://local/%s", env, got, err, tc.want)
			}
		})
	}
}

func TestIdentityWhoamiKeepsTheNativeAnswerBehindAnUnrecognisedProcess(t *testing.T) {
	const claudeID = "01a177db"
	env := []string{
		"RECADO_HARNESS=claude",
		"RECADO_ADDR=" + claudeID,
		"CODEX_THREAD_ID=" + identityCodex,
	}
	for _, tc := range []struct {
		name  string
		chain map[int]process
		want  string
	}{
		{
			name:  "a codex running as node inside claude answers codex",
			chain: ancestorChain("sh", "node", "claude"),
			want:  identityCodexID,
		},
		{
			name:  "a versioned codex inside claude answers codex",
			chain: ancestorChain("sh", "codex-0.1", "claude"),
			want:  identityCodexID,
		},
		{
			name:  "claude nested in codex answers claude",
			chain: ancestorChain("claude", "codex"),
			want:  claudeID,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (Identity{
				Harnesses: Default(),
				Env:       env,
				start:     400,
				processes: func() map[int]process { return tc.chain },
			}).Whoami()
			if err != nil || got != addr.Local(tc.want) {
				t.Fatalf("Whoami(%v) = %v, %v; want recado://local/%s", env, got, err, tc.want)
			}
		})
	}
}

func TestIdentityWhoamiAndHookAgentAgreeForCodexAndAgyMarkers(t *testing.T) {
	codex, _ := Default().Lookup("codex")
	agy, _ := Default().Lookup("agy")

	for _, tc := range []struct {
		name      string
		h         Harness
		whoamiEnv []string
		hookEnv   []string
		fallback  string
		want      string
	}{
		{
			name:      "codex session-start matches whoami in its shell",
			h:         codex,
			whoamiEnv: []string{"RECADO_HARNESS=codex", "RECADO_ADDR=worker", "CODEX_THREAD_ID=" + identityCodex},
			hookEnv:   []string{"RECADO_HARNESS=codex", "RECADO_ADDR=worker"},
			fallback:  identityCodexID,
			want:      identityCodexID,
		},
		{
			name:      "agy session-start matches whoami beside the same marker",
			h:         agy,
			whoamiEnv: []string{"RECADO_HARNESS=agy", "RECADO_ADDR=worker", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			hookEnv:   []string{"RECADO_HARNESS=agy", "RECADO_ADDR=worker", "ANTIGRAVITY_CONVERSATION_ID=" + identityConv},
			fallback:  "ffffffff",
			want:      identityConvID,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			who, err := (Identity{
				Harnesses: Default(),
				Env:       tc.whoamiEnv,
				start:     400,
				processes: func() map[int]process { return nil },
			}).Whoami()
			if err != nil || who != addr.Local(tc.want) {
				t.Fatalf("Whoami(%v) = %v, %v; want recado://local/%s", tc.whoamiEnv, who, err, tc.want)
			}
			hook, err := (Identity{Harnesses: Default(), Env: tc.hookEnv}).HookAgent(tc.h, tc.fallback)
			if err != nil || hook != tc.want {
				t.Fatalf("HookAgent(%s, %q) = %q, %v; want %q", tc.h.Name(), tc.fallback, hook, err, tc.want)
			}
			if string(who.Agent) != hook {
				t.Errorf("whoami = %s and session-start = %s; want the same id", who.Agent, hook)
			}
		})
	}
}

func TestIdentityWhoamiReadsNoProcessTableForOneHarness(t *testing.T) {
	ps := 0
	got, err := (Identity{
		Harnesses: Default(),
		Env:       []string{"CODEX_THREAD_ID=" + identityCodex},
		start:     400,
		processes: func() map[int]process {
			ps++
			return nil
		},
	}).Whoami()
	if err != nil || got != addr.Local(identityCodexID) {
		t.Fatalf("Whoami(codex only) = %v, %v; want recado://local/%s", got, err, identityCodexID)
	}
	if ps != 0 {
		t.Errorf("detecting one harness read the process table %d times; want none", ps)
	}
}
