package hook

import "testing"

// Shapes refused although they write nothing in the main checkout, and the real writes beside
// them that stay refused.
func TestHookBlockUnsafeCommandsContainerAndDataShapes(t *testing.T) {
	t.Parallel()
	root, env := bucFixture(t)
	const sql = "cat > /tmp/s/fk.sql <<'EOF'\nselect 1 where i.k @> c.conkey;\nEOF\n"
	const js = "CR=/tmp/s; cat > $CR/ui.mjs <<'EOF'\nawait page.evaluate(() => { go() });\nEOF\n"
	for _, c := range []struct {
		name, command string
		denied        bool
	}{
		{"docker rm", "docker rm -f perfaudit-pg >/dev/null", false},
		{"docker run then rm", "docker run -d --rm --name p redis redis-server --cluster-enabled yes >/dev/null && docker rm -f p >/dev/null", false},
		{"docker volume rm", "cd {MAIN} && docker volume rm v; podman compose rm s", false},
		{"sql fed to container psql", sql + "docker exec -i pg psql -U u -At < /tmp/s/fk.sql 2>&1 | head -60", false},
		{"program under timeout", js + "timeout 180 node $CR/ui.mjs $CR/ui.png", false},
		{"program copied then run", "cd /tmp && " + js + "cp $CR/ui.mjs ./ui-r1.mjs && node ui-r1.mjs; echo $?; rm -f ui-r1.mjs", false},

		{"real rm", "docker ps && rm f.txt", true},
		{"real rm after docker rm", "docker rm p; rm f.txt", true},
		{"rm under xargs", "xargs -I docker rm f.txt", true},
		{"docker run rm", "docker run -v .:/w alpine rm f.txt", true},
		{"docker cp into main", "docker cp p:/x {MAIN}/f.txt", true},
		{"docker cp into a container from main", "cd {MAIN} && docker cp /tmp/s/t.sql flow-postgres:/tmp/t.sql", false},
		{"plain cp to a colon name", "cd {MAIN} && cp /tmp/s/t.sql a:b", true},
		{"mv", "mv f.txt /tmp/s/f", true},
		{"cp", "cp /tmp/s/f f.txt", true},
		{"tee", "echo x | tee f.txt", true},
		{"sql fed to a shell", sql + "docker exec -i pg sh < /tmp/s/fk.sql", true},
		{"copy then run as shell", js + "cp $CR/ui.mjs ./x && sh x", true},
		{"copy then executed", js + "cp $CR/ui.mjs ./x && ./x", true},
		{"shell under timeout", js + "timeout 5 bash $CR/ui.mjs", true},
	} {
		got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": c.command}, "{MAIN}"), root), root, env)
		if (got.Stdout != "") != c.denied {
			t.Errorf("%s: denied=%v, want %v: %s", c.name, got.Stdout != "", c.denied, got.Stdout)
		}
	}
}
