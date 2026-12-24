// project.go holds the settings of a project, `.flow/project.yaml`: their
// type, the structural rules of the file and its only two loaders.

package core

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

const (
	projectYAML = ".flow/project.yaml"
	projectMD   = ".flow/project.md"
)

// The kinds of a loader's error, told apart with errors.Is. The message can
// quote the file, so a guard prints it through Sanitize.
var (
	ErrProjectNotConfigured = errors.New("project settings not configured")
	ErrProjectOutdated      = errors.New("project settings outdated")
	ErrProjectInvalid       = errors.New("project settings invalid")
)

type projectError struct {
	kind error
	msg  string
}

func (e *projectError) Error() string { return e.msg }
func (e *projectError) Unwrap() error { return e.kind }

// Command is a shell command or script, verbatim. The file must hold it as a
// `|` literal block: any other style lets YAML rewrite it.
type Command string

// Project is `.flow/project.yaml`. Its fields and their yaml tags are the
// closed key list; an absent section is nil.
type Project struct {
	Apps               []App               `yaml:"apps"`
	Run                *CommandSection     `yaml:"run"`
	Stop               *CommandSection     `yaml:"stop"`
	Lint               *CommandSection     `yaml:"lint"`
	Test               *CommandSection     `yaml:"test"`
	WorktreeSetup      *CommandSection     `yaml:"worktree_setup"`
	PostLand           *CommandSection     `yaml:"post_land"`
	Credentials        string              `yaml:"credentials"`
	Glossary           string              `yaml:"glossary"`
	PanelDiffExclude   []string            `yaml:"panel_diff_exclude"`
	QA                 *QA                 `yaml:"qa"`
	GraphCheck         *GraphCheck         `yaml:"graph_check"`
	VisualVerification *VisualVerification `yaml:"visual_verification"`
	WorkspaceIsolation *WorkspaceIsolation `yaml:"workspace_isolation"`

	root *yaml.Node
}

type App struct {
	Name  string `yaml:"name"`
	Root  string `yaml:"root"`
	Kind  string `yaml:"kind"`
	URL   string `yaml:"url"`
	Notes string `yaml:"notes"`
}

type CommandSection struct {
	Commands Command `yaml:"commands"`
	Notes    string  `yaml:"notes"`
}

type QA struct {
	Driver   string `yaml:"driver"`
	Viewport string `yaml:"viewport"`
	Helpers  string `yaml:"helpers"`
	Accounts string `yaml:"accounts"`
}

type GraphCheck struct {
	Paths  []string `yaml:"paths"`
	Graph  string   `yaml:"graph"`
	Select Command  `yaml:"select"`
	Notes  string   `yaml:"notes"`
}

type VisualVerification struct {
	UIPaths            []string    `yaml:"ui_paths"`
	RegressionCheckout string      `yaml:"regression_checkout"`
	DesignRepo         *DesignRepo `yaml:"design_repo"`
	Mockups            string      `yaml:"mockups"`
	Setup              Command     `yaml:"setup"`
	Start              Command     `yaml:"start"`
	Stop               Command     `yaml:"stop"`
	Verify             Command     `yaml:"verify"`
	Capture            Command     `yaml:"capture"`
	Specs              Command     `yaml:"specs"`
	Fingerprint        Command     `yaml:"fingerprint"`
	Notes              string      `yaml:"notes"`
}

type DesignRepo struct {
	Path   string `yaml:"path"`
	Remote string `yaml:"remote"`
}

type WorkspaceIsolation struct {
	Resources []Resource `yaml:"resources"`
	Create    Command    `yaml:"create"`
	Remove    Command    `yaml:"remove"`
	Orphans   Command    `yaml:"orphans"`
	Notes     string     `yaml:"notes"`
}

type Resource struct {
	Kind      string `yaml:"kind"`
	Variable  string `yaml:"variable"`
	Default   string `yaml:"default"`
	Workspace string `yaml:"workspace"`
}

// Node is the value at the dotted key, nil when the file does not declare it.
func (p *Project) Node(key string) *yaml.Node {
	n := p.root
	for part := range strings.SplitSeq(key, ".") {
		if n = mapValue(n, part); n == nil {
			return nil
		}
	}
	return n
}

func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// LoadProject reads root's settings from the working tree.
func LoadProject(env Env, root string) (*Project, error) {
	b, err := readProjectFile(env, root)
	if err != nil {
		return nil, err
	}
	return parseProject(root+"/"+projectYAML, b)
}

// LoadProjectHead reads root's settings from HEAD, so that an uncommitted edit
// never overrides the landed value, and from the working tree when HEAD has no
// settings file or root is not in a git repository. key is the dotted key the
// caller is about to read: warning, when not empty, says that the working tree
// is invalid or differs from HEAD there.
func LoadProjectHead(env Env, root, key string) (p *Project, warning string, err error) {
	git := ProjectGit(env)
	var entry string
	headMD := false
	// ls-tree reads its paths relative to root, wherever root is in the
	// repository. It fails outside one and before the first commit.
	if r := git("-C", root, "ls-tree", "HEAD", projectYAML, projectMD); r.Code == 0 {
		for _, l := range Lines(r.Stdout) {
			meta, path, _ := strings.Cut(l, "\t")
			switch path {
			case projectYAML:
				entry = meta
			case projectMD:
				headMD = true
			}
		}
	}
	if entry == "" {
		p, err = LoadProject(env, root)
		if headMD && errors.Is(err, ErrProjectNotConfigured) {
			err = outdated(root)
		}
		return p, "", err
	}

	path := root + "/" + projectYAML
	name := path + " at HEAD"
	f := strings.Fields(entry) // <mode> <type> <object>
	if len(f) != 3 || !strings.HasPrefix(f[0], "100") {
		return nil, "", invalid("%s is not a regular file", name)
	}
	r := git("-C", root, "cat-file", "blob", f[2])
	if r.Err != nil || r.Code != 0 {
		return nil, "", invalid("%s cannot be read: %s", name, gitFailure(r))
	}
	if p, err = parseProject(name, r.Stdout); err != nil {
		return nil, "", err
	}
	switch wt, wtErr := LoadProject(env, root); {
	case errors.Is(wtErr, ErrProjectInvalid):
		warning = fmt.Sprintf("the working tree's settings are invalid, using HEAD: %v", wtErr)
	case wtErr == nil && !sameNode(p.Node(key), wt.Node(key)):
		warning = fmt.Sprintf("%s differs from HEAD on %s, using HEAD: commit or restore it", path, key)
	}
	return p, warning, nil
}

// ProjectGit runs git in env.Dir without the caller's GIT_DIR, GIT_WORK_TREE
// and GIT_INDEX_FILE, which a hook sets and which would choose the repository.
func ProjectGit(env Env) func(args ...string) Result {
	var keep []string
	for _, kv := range os.Environ() {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE":
		default:
			keep = append(keep, kv)
		}
	}
	return func(args ...string) Result {
		return Runner(env)(Call{Name: "git", Args: args, Dir: env.Dir, Env: keep})
	}
}

func gitFailure(r Result) string {
	if r.Err != nil {
		return r.Err.Error()
	}
	return fmt.Sprintf("git exited %d: %s", r.Code, bytes.TrimSpace(r.Stderr))
}

func invalid(format string, args ...any) error {
	return &projectError{ErrProjectInvalid, fmt.Sprintf(format, args...)}
}

func outdated(root string) error {
	return &projectError{ErrProjectOutdated, fmt.Sprintf("%s/%s is no longer read — merge the base branch to get %s", root, projectMD, projectYAML)}
}

// readProjectFile is the working tree's file. It is never a link: the file
// comes with any pull request, and a link could name anything on the machine.
func readProjectFile(env Env, root string) ([]byte, error) {
	path := root + "/" + projectYAML
	st, err := os.Lstat(Abs(env, path))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Lstat(Abs(env, root+"/"+projectMD)); err == nil {
			return nil, outdated(root)
		}
		return nil, &projectError{ErrProjectNotConfigured, path + " does not exist"}
	case err != nil:
		return nil, invalid("%s cannot be read: %v", path, err)
	case !st.Mode().IsRegular():
		return nil, invalid("%s is not a regular file", path)
	}
	b, err := os.ReadFile(Abs(env, path))
	if err != nil {
		return nil, invalid("%s cannot be read: %v", path, err)
	}
	return b, nil
}

// parseProject checks the structural rules over b, called name in errors.
func parseProject(name string, b []byte) (*Project, error) {
	fail := func(line int, msg string) error { return invalid("%s: line %d: %s", name, line, msg) }

	// The library reports these bytes without their line.
	for i, l := range bytes.Split(b, []byte("\n")) {
		if !utf8.Valid(l) {
			return nil, fail(i+1, "not valid UTF-8")
		}
		if bytes.ContainsFunc(l, func(r rune) bool { return r < ' ' && r != '\t' && r != '\r' || r == 0x7f }) {
			return nil, fail(i+1, "control characters are not allowed")
		}
	}

	loader, err := yaml.NewLoader(bytes.NewReader(b))
	if err != nil {
		return nil, invalid("%s: %v", name, err)
	}
	syntax := func(err error) error {
		if le, ok := errors.AsType[*yaml.LoadError](err); ok && le.Mark.Line > 0 {
			return fail(le.Mark.Line, le.Message)
		}
		return invalid("%s: %v", name, err)
	}
	p := &Project{}
	var doc, second yaml.Node
	if err := loader.Load(&doc); errors.Is(err, io.EOF) {
		return p, nil // empty, or comments alone
	} else if err != nil {
		return nil, syntax(err)
	}
	if err := loader.Load(&second); err == nil {
		return nil, fail(second.Line, "a second document is not allowed")
	} else if !errors.Is(err, io.EOF) {
		return nil, syntax(err)
	}
	p.root = doc.Content[0]
	if line, msg := decodeNode(p.root, reflect.ValueOf(p).Elem(), "the file"); msg != "" {
		return nil, fail(line, msg)
	}
	return p, nil
}

// decodeNode sets v from n, called key in errors. It returns the line and the
// message of the first breach, "" when there is none.
func decodeNode(n *yaml.Node, v reflect.Value, key string) (line int, msg string) {
	if msg := plainNode(n); msg != "" {
		return n.Line, key + ": " + msg
	}
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return decodeNode(n, v.Elem(), key)
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return n.Line, key + " must be a mapping"
		}
		return decodeMapping(n, v)
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return n.Line, key + " must be a list"
		}
		v.Set(reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content)))
		for i, c := range n.Content {
			if line, msg := decodeNode(c, v.Index(i), "an item of "+key); msg != "" {
				return line, msg
			}
		}
		return 0, ""
	}
	if v.Type() == reflect.TypeFor[Command]() {
		if n.Kind != yaml.ScalarNode || n.Style&yaml.LiteralStyle == 0 {
			return n.Line, key + " must be a `|` literal block"
		}
	} else if n.Kind != yaml.ScalarNode || (n.Tag != "!!str" && n.Tag != "!!int" && n.Tag != "!!float") {
		return n.Line, key + " must be a string"
	}
	v.SetString(n.Value)
	return 0, ""
}

func decodeMapping(n *yaml.Node, v reflect.Value) (line int, msg string) {
	fields := map[string]reflect.Value{}
	for i := range v.NumField() {
		if tag := v.Type().Field(i).Tag.Get("yaml"); tag != "" {
			fields[tag] = v.Field(i)
		}
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k := n.Content[i]
		if msg := plainNode(k); msg != "" {
			return k.Line, "a key: " + msg
		}
		if k.Kind != yaml.ScalarNode {
			return k.Line, "a key must be a string"
		}
		// One line of output per error, whatever the key holds.
		name := strings.ReplaceAll(k.Value, "\n", " ")
		field, known := fields[k.Value]
		switch {
		case !known:
			return k.Line, fmt.Sprintf("unknown key `%s`", name)
		case seen[k.Value]:
			return k.Line, fmt.Sprintf("duplicate key `%s`", name)
		}
		seen[k.Value] = true
		if line, msg := decodeNode(n.Content[i+1], field, "`"+name+"`"); msg != "" {
			return line, msg
		}
	}
	return 0, ""
}

// plainNode refuses the YAML features that make a value differ from its text.
// An alias needs no case: its anchor stands before it and is refused first.
func plainNode(n *yaml.Node) string {
	switch {
	case n.Anchor != "":
		return "an anchor is not allowed"
	case n.Tag == "!" || n.Style&yaml.TaggedStyle != 0:
		return "a value starting with `!` is a YAML tag, which is not allowed"
	}
	return ""
}

// sameNode is whether a and b hold the same value, however each is written.
func sameNode(a, b *yaml.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind != b.Kind || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameNode(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}
