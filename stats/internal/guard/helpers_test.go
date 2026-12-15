package guard

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/guard/plans"
)

// The rows below pin the helpers' own outputs: sha256.go (known SHA-256
// vectors), specroot.go (the retired scripts/lib/spec-root.sh's documented
// branches), changeplan.go (every case of its deleted bash twin's harness,
// named after its ok: label) and the `## visual verification` section reader.

func TestSHA256Hex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	} {
		if got := core.Sha256Hex(tc.in); got != tc.want {
			t.Errorf("sha256Hex(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}

	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	nul := filepath.Join(dir, "nul")
	guardtest.WriteFile(t, empty, "")
	guardtest.WriteFile(t, nul, "a\x00b")
	for _, tc := range []struct{ path, want string }{
		{empty, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		// A NUL byte survives: the file's bytes are hashed, never a string copy.
		{nul, "59b271ae1bbcb1d31d41929817f4b16fb439eb4f31520b5ad1d5ce98920a7138"},
	} {
		got, err := core.Sha256HexFile(tc.path)
		if err != nil {
			t.Fatalf("sha256HexFile(%s): %v", tc.path, err)
		}
		if got != tc.want {
			t.Errorf("sha256HexFile(%s) = %s, want %s", tc.path, got, tc.want)
		}
	}
	if _, err := core.Sha256HexFile(filepath.Join(dir, "absent")); err == nil {
		t.Error("sha256HexFile on an absent file: want an error")
	}
}

func TestSpecRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want, stderr string
		trees              []string
	}{
		{"neither tree is .flow", ".flow", "", nil},
		{".flow only", ".flow", "", []string{".flow/changes"}},
		{"spectre only", "spectre", "", []string{"spectre/changes"}},
		{"openspec only", "openspec", "", []string{"openspec/changes"}},
		{"both .flow and spectre with open change: .flow wins and reports", ".flow",
			"spec-root: DIR carries both .flow/changes/ and spectre/changes/ — using .flow/\n",
			[]string{".flow/changes", "spectre/changes/open-change"}},
		{"both .flow and archived spectre: silent", ".flow", "",
			[]string{".flow/changes", "spectre/changes/archive/old-change"}},
		// An openspec/changes/ holding archive/ alone is frozen history.
		{"a frozen openspec tree beside spectre/ is .flow", ".flow", "", []string{"openspec/changes/archive/old", "spectre"}},
		{"a frozen openspec tree alone is openspec", "openspec", "", []string{"openspec/changes/archive/old"}},
		{"an open openspec change beside spectre/ is openspec", "openspec", "", []string{"openspec/changes/open-change", "spectre"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, tree := range tc.trees {
				guardtest.Mkdir(t, dir+"/"+tree)
			}
			var stderr bytes.Buffer
			if got := core.SpecRootLeaf(dir, &stderr); got != tc.want {
				t.Errorf("specRootLeaf = %q, want %q", got, tc.want)
			}
			if want := strings.ReplaceAll(tc.stderr, "DIR", dir); stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

// cpEnv is an Env that finds a `flow` on PATH (an empty executable: nothing
// runs it) and answers every command through fake.
func cpEnv(t *testing.T, bin string, fake *guardtest.FakeExec) core.Env {
	t.Helper()
	guardtest.WriteFile(t, bin+"/flow", "")
	if err := os.Chmod(bin+"/flow", 0o755); err != nil {
		t.Fatal(err)
	}
	return core.Env{Exec: fake.Run, Getenv: func(k string) string {
		if k == "PATH" {
			return bin
		}
		return ""
	}}
}

func TestChangePlan(t *testing.T) {
	t.Parallel()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := work + "/bin"
	// The default env's store and git answer nothing, as an unreachable store
	// and a repository whose common dir cannot be read do.
	env := cpEnv(t, bin, &guardtest.FakeExec{})

	satellite := func(dir, ref string) {
		guardtest.Mkdir(t, dir+"/spectre/changes/sat-change")
		guardtest.WriteFile(t, dir+"/spectre/changes/sat-change/link.md", "## Part of\n\n`"+ref+"`\n")
	}
	plan := func(tree, id string) string {
		d := tree + "/spectre/changes/" + id
		guardtest.WriteFile(t, d+"/tasks.md", "# plan\n\n- [ ] 1. do a thing\n")
		return d
	}
	peers := func(tree, line string) { guardtest.WriteFile(t, tree+"/spectre/peers", line+"\n") }

	// Case 1: a plain change.
	plain := work + "/case1-worktree"
	plainDir := plan(plain, "plain-change")
	// Case 2: a satellite with the canonical worktree passed.
	sat2, canon2 := work+"/case2-satellite", work+"/case2-canonical"
	satellite(sat2, "peerx:canon-change")
	canon2Dir := plan(canon2, "canon-change")
	// Case 3: a satellite resolving through peers.
	sat3, peer3 := work+"/case3-parent/sat-tree", work+"/case3-parent/peer-tree"
	satellite(sat3, "peery:canon-change")
	peers(sat3, "peery ../peer-tree")
	peer3Dir := plan(peer3, "canon-change")
	// Case 2b: canonical worktree passed but empty — never falls back to peers.
	sat2b, canon2b := work+"/case2b-parent/sat-tree", work+"/case2b-canonical"
	guardtest.Mkdir(t, canon2b+"/spectre/changes")
	satellite(sat2b, "peerw:canon-change")
	peers(sat2b, "peerw ../peer-tree")
	plan(work+"/case2b-parent/peer-tree", "canon-change")
	// Case 4: a peer declared but not checked out.
	sat4 := work + "/case4-parent/sat-tree"
	satellite(sat4, "ghost:canon-change")
	peers(sat4, "ghost ../not-checked-out")
	// Case 5: a link.md with `## Parts`, no `## Part of`.
	canon5 := work + "/case5-canonical"
	plan(canon5, "canon-change")
	guardtest.WriteFile(t, canon5+"/spectre/changes/canon-only-satellite-dir/link.md",
		"## Parts\n\n`peerz:some-part`\n\n## Merge order\n\n1. `.`\n2. `peerz`\n")
	// Case 5b: an empty `## Part of` must not read past the next heading.
	sat5b, peer5b := work+"/case5b-worktree", work+"/case5b-peer"
	guardtest.WriteFile(t, sat5b+"/spectre/changes/sat-change/link.md", "## Part of\n\n## Parts\n\n`peerz:some-part`\n")
	peers(sat5b, "peerz ../case5b-peer")
	plan(peer5b, "some-part")
	// Case 6a-6c: containment — change name, peer name, canonical change id.
	bad6 := work + "/case6-worktree"
	guardtest.Mkdir(t, bad6+"/spectre/changes")
	guardtest.WriteFile(t, bad6+"/secret/tasks.md", "# secret\n")
	sat6b := work + "/case6b-worktree"
	satellite(sat6b, "../escape:canon-change")
	peers(sat6b, "../escape ../elsewhere")
	plan(work+"/elsewhere", "canon-change")
	sat6c, canon6c := work+"/case6c-worktree", work+"/case6c-canonical"
	satellite(sat6c, "peerx:../escape")
	guardtest.WriteFile(t, canon6c+"/spectre/escape/tasks.md", "# escaped\n")
	// Case 10-10f: the absent-local-dir branch.
	sat10, canon10 := work+"/case10-no-dir", work+"/case10-canonical"
	guardtest.Mkdir(t, sat10+"/spectre/changes")
	canon10Dir := plan(canon10, "x-repo-change")
	sat10b := work + "/case10b-no-dir"
	guardtest.Mkdir(t, sat10b+"/spectre/changes")
	sat10c, canon10c := work+"/case10c-satellite", work+"/case10c-canonical"
	satellite(sat10c, "peerx:canon-change")
	plan(canon10c, "sat-change")
	sat10d, canon10d := work+"/case10d-empty-scaffold", work+"/case10d-canonical"
	guardtest.Mkdir(t, sat10d+"/spectre/changes/x-repo-change")
	canon10dDir := plan(canon10d, "x-repo-change")
	sat10e := work + "/case10e-empty-scaffold"
	guardtest.Mkdir(t, sat10e+"/spectre/changes/x-repo-change")
	sat10f, canon10f := work+"/case10f-parts-only-link", work+"/case10f-canonical"
	guardtest.WriteFile(t, sat10f+"/spectre/changes/sat-change/link.md", "## Parts\n\n`peerq:some-part`\n")
	plan(canon10f, "sat-change")
	// Case 11: peers resolve beside the MAIN checkout, from a linked worktree
	// whose parent holds no peer checkout.
	main11, wt11, peer11 := work+"/case11-main", work+"/case11-wtroot/kan-11-worktree", work+"/case11-peer"
	for _, tree := range []string{main11, wt11} {
		satellite(tree, "peerv:canon-change")
		peers(tree, "peerv ../case11-peer")
	}
	plan(peer11, "canon-change")
	// Case 11d: a separate-git-dir primary, and a linked worktree of it.
	sgd11, wt11d, peer11d := work+"/case11d-sgd", work+"/case11d-wtroot/wt", work+"/case11d-peer"
	gitdir11d := work + "/case11d-elsewhere/gitdirs/repo.git"
	for _, tree := range []string{sgd11, wt11d} {
		satellite(tree, "peeru:canon-change")
		peers(tree, "peeru ../case11d-peer")
	}
	peer11dDir := plan(peer11d, "canon-change")
	plan(work+"/case11d-elsewhere/case11d-peer", "canon-change") // the decoy
	// Case 11e: core.worktree in the common dir's config names the main checkout.
	wt11e, main11e, peer11e := work+"/case11e-wt", work+"/case11e-main", work+"/case11e-peer"
	satellite(wt11e, "peert:canon-change")
	peers(wt11e, "peert ../case11e-peer")
	peer11eDir := plan(peer11e, "canon-change")
	guardtest.Mkdir(t, main11e)

	commonDir := func(wt, common string) map[string]core.Result {
		return map[string]core.Result{"git -C " + wt + " rev-parse --path-format=absolute --git-common-dir": {Stdout: []byte(common + "\n")}}
	}
	gitEnv := func(answers ...map[string]core.Result) core.Env {
		all := map[string]core.Result{}
		for _, a := range answers {
			for k, v := range a {
				all[k] = v
			}
		}
		return cpEnv(t, bin, &guardtest.FakeExec{Answers: all})
	}
	absGitDir := func(wt, dir string) map[string]core.Result {
		return map[string]core.Result{"git -C " + wt + " rev-parse --absolute-git-dir": {Stdout: []byte(dir + "\n")}}
	}
	coreWorktree := func(common, cw string) map[string]core.Result {
		return map[string]core.Result{"git config --file " + common + "/config core.worktree": {Stdout: []byte(cw + "\n")}}
	}
	env11 := gitEnv(commonDir(wt11, main11+"/.git"), commonDir(main11, main11+"/.git"))
	env11d := gitEnv(commonDir(sgd11, gitdir11d), absGitDir(sgd11, gitdir11d),
		commonDir(wt11d, gitdir11d), absGitDir(wt11d, gitdir11d+"/worktrees/wt"))
	env11eAbs := gitEnv(commonDir(wt11e, work+"/case11e-x/.git"), coreWorktree(work+"/case11e-x/.git", main11e))
	env11eRel := gitEnv(commonDir(wt11e, work+"/case11e-x/gd"), coreWorktree(work+"/case11e-x/gd", "../../case11e-main"))

	// A nil wantErr means stderr is not asserted (the bash case discarded it).
	type row struct {
		name, fn                    string // fn: path, dir or ref
		worktree, change, canonical string
		want                        string
		rc                          int
		env                         core.Env
		wantErr                     *string
	}
	none := ""
	rows := []row{
		{name: "case 1: a plain change resolves at exit 0", fn: "path", worktree: plain, change: "plain-change", want: plainDir + "/tasks.md"},
		{name: "case 1 dir: a plain change's directory resolves at exit 0", fn: "dir", worktree: plain, change: "plain-change", want: plainDir},
		{name: "case 2: a satellite with the canonical worktree passed resolves at exit 0", fn: "path", worktree: sat2, change: "sat-change", canonical: canon2, want: canon2Dir + "/tasks.md"},
		{name: "case 2 dir: a satellite's directory resolves at exit 0", fn: "dir", worktree: sat2, change: "sat-change", canonical: canon2, want: canon2Dir},
		{name: "case 3: a satellite resolving through peers resolves at exit 0", fn: "path", worktree: sat3, change: "sat-change", want: peer3Dir + "/tasks.md"},
		{name: "case 2b: a canonical worktree passed with no plan there does not fall back to peers", fn: "path", worktree: sat2b, change: "sat-change", canonical: canon2b, rc: 1},
		{name: "case 4: a satellite whose peer is absent cannot resolve", fn: "path", worktree: sat4, change: "sat-change", rc: 1},
		{name: "case 5: a link.md with no ## Part of cannot resolve", fn: "path", worktree: canon5, change: "canon-only-satellite-dir", rc: 1},
		{name: "case 5b: an empty ## Part of does not read past the next heading", fn: "path", worktree: sat5b, change: "sat-change", rc: 1},
		{name: "case 6a: a change name outside the allowlist is rejected", fn: "path", worktree: bad6, change: "../../secret", rc: 1},
		{name: "case 6b: a peer name outside the allowlist is rejected", fn: "path", worktree: sat6b, change: "sat-change", rc: 1},
		{name: "case 6c: a canonical change id outside the allowlist is rejected", fn: "path", worktree: sat6c, change: "sat-change", canonical: canon6c, rc: 1},
		{name: "case 7: a local plan has no ref", fn: "ref", worktree: plain, change: "plain-change", rc: 1},
		{name: "case 8: a satellite's ref resolves at exit 0", fn: "ref", worktree: sat2, change: "sat-change", want: "peerx:canon-change"},
		{name: "case 8b: the peers-only satellite's ref resolves too", fn: "ref", worktree: sat3, change: "sat-change", want: "peery:canon-change"},
		{name: "case 9: a ## Parts-only link.md is not a satellite and has no ref", fn: "ref", worktree: canon5, change: "canon-only-satellite-dir", rc: 1},
		{name: "case 10: absent local dir resolves the canonical worktree's same-named plan", fn: "path", worktree: sat10, change: "x-repo-change", canonical: canon10, want: canon10Dir + "/tasks.md"},
		{name: "case 10 dir: the absent-dir resolution prints the canonical change directory", fn: "dir", worktree: sat10, change: "x-repo-change", canonical: canon10, want: canon10Dir},
		{name: "case 10b: absent local dir without a canonical worktree stays unresolvable", fn: "path", worktree: sat10b, change: "x-repo-change", rc: 1},
		{name: "case 10c: satellite dir with link.md and no tasks.md never takes the absent-dir branch", fn: "path", worktree: sat10c, change: "sat-change", canonical: canon10c, rc: 1},
		{name: "case 10d: empty local change dir with a canonical worktree resolves the same-named plan", fn: "path", worktree: sat10d, change: "x-repo-change", canonical: canon10d, want: canon10dDir + "/tasks.md"},
		{name: "case 10e: empty local change dir without a canonical worktree stays unresolvable", fn: "path", worktree: sat10e, change: "x-repo-change", rc: 1},
		{name: "case 10f: local dir with a link.md never takes the empty-dir branch", fn: "path", worktree: sat10f, change: "sat-change", canonical: canon10f, rc: 1},
		{name: "case 11: peer path resolves from a worktree whose parent holds no peer checkout", fn: "path", worktree: wt11, change: "sat-change", want: peer11 + "/spectre/changes/canon-change/tasks.md", env: env11},
		{name: "case 11b: peer path still resolves from the main checkout itself", fn: "path", worktree: main11, change: "sat-change", want: peer11 + "/spectre/changes/canon-change/tasks.md", env: env11},
		{name: "case 11c: unreadable git common dir falls back to worktree-relative resolution", fn: "path", worktree: sat3, change: "sat-change", want: peer3Dir + "/tasks.md"},
		{name: "case 11d: a linked worktree of a separate-git-dir primary refuses rather than resolving the gitdir-side decoy", fn: "path", worktree: wt11d, change: "sat-change", rc: 1, env: env11d},
		{name: "case 11d: the separate-git-dir primary itself resolves the real peer", fn: "path", worktree: sgd11, change: "sat-change", want: peer11dDir + "/tasks.md", env: env11d},
		{name: "case 11e: an absolute core.worktree names the main checkout", fn: "path", worktree: wt11e, change: "sat-change", want: peer11eDir + "/tasks.md", env: env11eAbs},
		{name: "case 11e: a relative core.worktree is read beside the common dir", fn: "path", worktree: wt11e, change: "sat-change", want: peer11eDir + "/tasks.md", env: env11eRel},
		{name: "case 6a stderr: the rejected change name is explained", fn: "path", worktree: bad6, change: "../../secret", rc: 1,
			wantErr: guardtest.Ptr("change-plan: change name '../../secret' is not a plain change name — it must start with a letter or digit and contain only letters, digits, '.', '_' and '-'\n")},
		{name: "case 6b stderr: the rejected peer name is explained", fn: "path", worktree: sat6b, change: "sat-change", rc: 1,
			wantErr: guardtest.Ptr("change-plan: peer name '../escape' in " + sat6b + "/spectre/changes/sat-change/link.md is not a plain peer name — it must start with a letter or digit and contain only letters, digits, '.', '_' and '-'\n")},
		{name: "case 6c stderr: the rejected canonical change id is explained", fn: "path", worktree: sat6c, change: "sat-change", canonical: canon6c, rc: 1,
			wantErr: guardtest.Ptr("change-plan: canonical change id '../escape' in " + sat6c + "/spectre/changes/sat-change/link.md is not a plain change id — it must start with a letter or digit and contain only letters, digits, '.', '_' and '-'\n")},
	}

	// The store cases: `flow state find <key>` answered from a fixture; an
	// empty fixture is an unreachable store.
	store := func(key, fixture string) (core.Env, *guardtest.FakeExec) {
		r := core.Result{Stdout: []byte(fixture)}
		if fixture == "" {
			r = core.Result{Stderr: []byte("flow: store unreachable\n"), Code: 1}
		}
		fake := &guardtest.FakeExec{Answers: map[string]core.Result{bin + "/flow state find " + key: r}}
		return cpEnv(t, bin, fake), fake
	}
	record := func(project, tree string) string {
		return `{"projectKey":"` + project + `","name":"x","worktrees":{"` + tree + `":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`
	}
	case11s, canon11s := work+"/case11s-no-dir", work+"/case11s-canonical"
	guardtest.Mkdir(t, case11s+"/spectre/changes")
	canon11sDir := plan(canon11s, "x-repo-plan")
	env11s, fake11s := store("x-repo-plan", `{"source":"store","complete":true,"records":[{"projectKey":"proj-a","name":"x-repo-plan","worktrees":{"`+case11s+`":null,"`+canon11s+`":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}]}`)
	case12, canon12 := work+"/case12-satellite", work+"/case12-canonical"
	satellite(case12, "storepeer:canon-plan")
	canon12Dir := plan(canon12, "canon-plan")
	env12, fake12 := store("canon-plan", `{"records":[`+record("proj-a", canon12)+`]}`)
	case13, tree13a, tree13b := work+"/case13-no-dir", work+"/case13-tree-a", work+"/case13-tree-b"
	guardtest.Mkdir(t, case13+"/spectre/changes")
	plan(tree13a, "ambig-plan")
	plan(tree13b, "ambig-plan")
	env13, _ := store("ambig-plan", `{"records":[`+record("proj-a", tree13a)+","+record("proj-b", tree13b)+`]}`)
	case14, canon14, peer14 := work+"/case14-satellite", work+"/case14-canonical-empty", work+"/case14-peer"
	satellite(case14, "skippeer:canon-change")
	peers(case14, "skippeer ../case14-peer")
	guardtest.Mkdir(t, canon14+"/spectre/changes")
	plan(peer14, "canon-change")
	env14, fake14 := store("canon-change", `{"records":[`+record("proj-a", peer14)+`]}`)
	case14b, canon14b := work+"/case14b-no-dir", work+"/case14b-canonical-empty"
	guardtest.Mkdir(t, case14b+"/spectre/changes")
	guardtest.Mkdir(t, canon14b+"/spectre/changes")
	env14b, fake14b := store("x-repo-change", `{"records":[`+record("proj-a", work+"/case14b-elsewhere")+`]}`)
	case15 := work + "/case15-no-dir"
	guardtest.Mkdir(t, case15+"/spectre/changes")
	env15, _ := store("lonely-plan", "")
	// Case 16: only an archived copy of the change, no live directory -- it
	// does not resolve: integrate drops a change's directory, and no reader
	// falls back to the archive; 16b: a live directory resolves beside an
	// archived one; 16c: an archive holding other changes only.
	case16 := work + "/case16-archived"
	plan(case16, "archive/arch-change")
	case16b := work + "/case16b-both"
	case16bDir := plan(case16b, "arch-change")
	plan(case16b, "archive/arch-change")
	case16c := work + "/case16c-neither"
	plan(case16c, "archive/other-change")
	// 16d: a satellite whose canonical worktree holds the change archived
	// only -- unresolved too.
	sat16d, canon16d := work+"/case16d-satellite", work+"/case16d-canonical"
	satellite(sat16d, "peerx:canon-change")
	plan(canon16d, "archive/canon-change")

	rows = append(rows,
		row{name: "store-resolves-absent-dir: the record's worktrees map resolves the plan's directory", fn: "dir", worktree: case11s, change: "x-repo-plan", want: canon11sDir, env: env11s},
		row{name: "store-resolves-satellite-without-peers: the record under the link's canonical id resolves", fn: "path", worktree: case12, change: "sat-change", want: canon12Dir + "/tasks.md", env: env12},
		row{name: "store-ambiguity-refuses: two resolving projects refuse with the ambiguity code 3", fn: "dir", worktree: case13, change: "ambig-plan", rc: 3, env: env13,
			wantErr: guardtest.Ptr("change-plan: ambiguous state-record resolution for 'ambig-plan': project proj-a resolves to " + tree13a + "/spectre/changes/ambig-plan\n" +
				"change-plan: ambiguous state-record resolution for 'ambig-plan': project proj-b resolves to " + tree13b + "/spectre/changes/ambig-plan\n")},
		row{name: "store-skipped-when-canonical-arg: a supplied canonical worktree never falls back to the store", fn: "path", worktree: case14, change: "sat-change", canonical: canon14, rc: 1, env: env14},
		row{name: "store-skipped-when-canonical-arg: the absent-dir site never falls back to the store behind a supplied canonical worktree", fn: "path", worktree: case14b, change: "x-repo-change", canonical: canon14b, rc: 1, env: env14b},
		row{name: "store-unavailable-stays-unresolvable: an unreachable store cannot resolve", fn: "path", worktree: case15, change: "lonely-plan", rc: 1, env: env15, wantErr: &none},
		row{name: "case 16: an archived change with no live directory does not resolve", fn: "path", worktree: case16, change: "arch-change", rc: 1, wantErr: &none},
		row{name: "case 16 dir: an archived change's directory does not resolve", fn: "dir", worktree: case16, change: "arch-change", rc: 1, wantErr: &none},
		row{name: "case 16b: a live change directory resolves beside an archived one", fn: "dir", worktree: case16b, change: "arch-change", want: case16bDir},
		row{name: "case 16d: a satellite does not resolve its canonical worktree's archived plan", fn: "dir", worktree: sat16d, change: "sat-change", canonical: canon16d, rc: 1, wantErr: &none},
		row{name: "case 16c: neither a live nor an archived directory cannot resolve", fn: "dir", worktree: case16c, change: "arch-change", rc: 1, wantErr: &none},
	)

	t.Run("rows", func(t *testing.T) {
		for _, r := range rows {
			t.Run(r.name, func(t *testing.T) {
				t.Parallel()
				e := r.env
				if e.Getenv == nil {
					e = env
				}
				var stderr bytes.Buffer
				var got string
				var rc int
				switch r.fn {
				case "path":
					got, rc = plans.PlanPath(e, &stderr, r.worktree, r.change, r.canonical)
				case "dir":
					got, rc = plans.PlanDir(e, &stderr, r.worktree, r.change, r.canonical)
				case "ref":
					var ok bool
					got, ok = plans.PlanRef(&stderr, r.worktree, r.change)
					if !ok {
						rc = 1
					}
				}
				if got != r.want || rc != r.rc {
					t.Errorf("got (%q, %d), want (%q, %d); stderr=%q", got, rc, r.want, r.rc, stderr.String())
				}
				if r.wantErr != nil && stderr.String() != *r.wantErr {
					t.Errorf("stderr = %q, want %q", stderr.String(), *r.wantErr)
				}
			})
		}
	})

	flowCalls := func(f *guardtest.FakeExec) []string {
		var out []string
		for _, c := range f.Calls {
			if c.Name == bin+"/flow" {
				out = append(out, strings.Join(c.Args, " "))
			}
		}
		return out
	}
	for _, c := range []struct {
		name string
		fake *guardtest.FakeExec
		want []string
	}{
		{"store-resolves-absent-dir: the store was asked for the change's own name", fake11s, []string{"state find x-repo-plan"}},
		{"store-resolves-satellite-without-peers: the store was asked under the link's canonical id", fake12, []string{"state find canon-plan"}},
		{"store-skipped-when-canonical-arg: the store was never consulted", fake14, nil},
		{"store-skipped-when-canonical-arg: the absent-dir site never consulted the store", fake14b, nil},
	} {
		if got := flowCalls(c.fake); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: calls = %q, want %q", c.name, got, c.want)
		}
	}
}

// PlainChangeName refuses the empty name: a satellite ref such as `:change`
// hands it an empty peer name, which must be refused rather than indexed.
func TestPlainNameRefusesEmpty(t *testing.T) {
	t.Parallel()
	if core.PlainChangeName("") {
		t.Fatal(`plainChangeName("") = true, want false`)
	}
}

// ChangeDir never resolves into changes/archive/: integrate drops the
// change directory instead of moving it.
func TestChangeDirIsLiveOnly(t *testing.T) {
	t.Parallel()
	changes := filepath.Join(t.TempDir(), "changes")
	guardtest.WriteFile(t, filepath.Join(changes, "archive", "kan-1", "tasks.md"), "- [ ] 1. One\n")
	if got, want := plans.ChangeDir(changes, "kan-1"), changes+"/kan-1"; got != want {
		t.Fatalf("ChangeDir = %s; want %s", got, want)
	}
}

// TestVisualSection pins HeadingCount, SectionLines and TrimGlobElement:
// the `## visual verification` heading count, the section's line set under
// the visual scripts' shared awk rule, and a glob element's edge trim.
func TestVisualSection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		text  string
		count int
		lines []core.Line
	}{
		{"section at file end", "# P\n\n## visual verification\n| a | b |\nlast", 1,
			[]core.Line{{No: 4, Text: "| a | b |"}, {No: 5, Text: "last"}}},
		{"closed by ## next", "## visual verification\nin\n## next\nout\n", 1,
			[]core.Line{{No: 2, Text: "in"}}},
		{"### sub stays inside", "## visual verification\na\n### sub\nb\n## next\nc\n", 1,
			[]core.Line{{No: 2, Text: "a"}, {No: 4, Text: "b"}}},
		{"# top closes it", "## visual verification\na\n# top\nb\n", 1,
			[]core.Line{{No: 2, Text: "a"}}},
		{"heading case and trailing spaces", "##   Visual VERIFICATION \t\nx\n", 1,
			[]core.Line{{No: 2, Text: "x"}}},
		{"CRLF", "## visual verification\r\n| a | b |\r\n## next\r\nz\r\n", 1,
			[]core.Line{{No: 2, Text: "| a | b |\r"}}},
		{"BOM", "\xef\xbb\xbf## visual verification\nx\n", 1,
			[]core.Line{{No: 2, Text: "x"}}},
		{"two sections", "## visual verification\na\n## other\nb\n## Visual Verification\nc\n", 2,
			[]core.Line{{No: 2, Text: "a"}, {No: 6, Text: "c"}}},
		{"no section", "# P\n## lint\nx\n", 0, nil},
		{"deeper own heading is not the section", "### visual verification\nx\n", 0, nil},
		{"no space after ## is not a heading match", "##visual verification\nx\n", 0, nil},
		{"#-line without a space is a section line", "## visual verification\n#tag\n", 1,
			[]core.Line{{No: 2, Text: "#tag"}}},
		{"non-ASCII fold is not ASCII", "## vİsual verification\nx\n", 0, nil},
		{"NUL ends the heading line", "## visual verification\x00x\n| a | b |\n", 1,
			[]core.Line{{No: 2, Text: "| a | b |"}}},
		{"NUL ends a section line", "## visual verification\n| ui paths | `a/**`\x00 |\n", 1,
			[]core.Line{{No: 2, Text: "| ui paths | `a/**`"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := core.HeadingCount(tc.text); got != tc.count {
				t.Errorf("vvHeadingCount = %d, want %d", got, tc.count)
			}
			if got := core.SectionLines(tc.text); !reflect.DeepEqual(got, tc.lines) {
				t.Errorf("SectionLines = %#v, want %#v", got, tc.lines)
			}
		})
	}
	for in, want := range map[string]string{
		" `a/**` ":        "a/**",
		"\t` my dir/*`\t": "my dir/*",
		"```":             "",
		"a`b":             "a`b",
		"\r`x`":           "\r`x",
	} {
		if got := core.TrimGlobElement(in); got != want {
			t.Errorf("trimGlobElement(%q) = %q, want %q", in, got, want)
		}
	}
}
