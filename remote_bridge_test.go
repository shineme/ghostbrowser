package main

import (
	"bufio"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every App method that opens a native dialog must be refused remotely.
func TestRemoteDenyCoversDialogs(t *testing.T) {
	fs := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fs, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || !fd.Name.IsExported() || fd.Body == nil {
				continue
			}
			if st, ok := fd.Recv.List[0].Type.(*ast.StarExpr); !ok || st.X.(*ast.Ident).Name != "App" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if se, ok := n.(*ast.SelectorExpr); ok && strings.HasSuffix(se.Sel.Name, "Dialog") {
					if _, denied := remoteDeny[fd.Name.Name]; !denied {
						t.Errorf("%s opens a native dialog but is not in remoteDeny", fd.Name.Name)
					}
				}
				return true
			})
		}
	}
}

func rcall(t *testing.T, c *http.Client, base, m string, args ...any) (json.RawMessage, string) {
	t.Helper()
	if args == nil {
		args = []any{}
	}
	b, _ := json.Marshal(map[string]any{"m": m, "a": args})
	req, _ := http.NewRequest("POST", base+"/api/call", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", base)
	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("%s: HTTP %d", m, r.StatusCode)
	}
	var out struct {
		R json.RawMessage `json:"r"`
		E string          `json:"e"`
	}
	_ = json.NewDecoder(r.Body).Decode(&out)
	return out.R, out.E
}

func TestRemoteBridge(t *testing.T) {
	s, base, stop := remoteTestServer(t, "secret-123")
	defer stop()
	remoteApp = &App{store: s}
	defer func() { remoteApp = nil }()

	// signed out: app redirects to login, calls are refused
	nc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if r, _ := nc.Get(base + "/app"); r.StatusCode != 302 {
		t.Fatalf("app signed out: %d", r.StatusCode)
	}
	if r, _ := http.Post(base+"/api/call", "application/json", strings.NewReader(`{"m":"ListProfiles"}`)); r.StatusCode != 401 {
		t.Fatalf("call signed out: %d", r.StatusCode)
	}

	c, _ := remoteLogin(t, base, "secret-123")
	r, err := c.Get(base + "/app")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if !strings.Contains(string(page), `/app/bridge.js`) || !strings.Contains(string(page), "/assets/") {
		t.Fatalf("app page: %.300s", page)
	}

	// events stream
	evs := make(chan string, 10)
	go func() {
		req, _ := http.NewRequest("GET", base+"/api/events", nil)
		er, err := c.Do(req)
		if err != nil {
			return
		}
		sc := bufio.NewScanner(er.Body)
		for sc.Scan() {
			if l := sc.Text(); strings.HasPrefix(l, "data: ") {
				evs <- l[6:]
			}
		}
	}()
	time.Sleep(300 * time.Millisecond)

	// create, edit, delete a profile remotely
	res, e := rcall(t, c, base, "CreateProfiles", "远程", "windows", 2, "", "")
	if e != "" {
		t.Fatal(e)
	}
	var made []Profile
	_ = json.Unmarshal(res, &made)
	if len(made) != 2 {
		t.Fatalf("created %d", len(made))
	}
	p := made[0]
	p.Name = "远程改过的名字"
	p.Notes = "from phone"
	if _, e := rcall(t, c, base, "SaveProfile", p); e != "" {
		t.Fatal(e)
	}
	if got, _ := s.GetProfile(p.ID); got == nil || got.Name != "远程改过的名字" {
		t.Fatalf("save not applied: %+v", got)
	}
	if _, e := rcall(t, c, base, "DeleteProfiles", []string{made[1].ID}); e != "" {
		t.Fatal(e)
	}
	res, _ = rcall(t, c, base, "ListProfiles")
	var list []Profile
	_ = json.Unmarshal(res, &list)
	if len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("list after delete: %d", len(list))
	}

	// host-only and remote-protected
	if _, e := rcall(t, c, base, "PickFolder"); !strings.Contains(e, "远程访问不支持") {
		t.Fatalf("dialog not refused: %q", e)
	}
	if _, e := rcall(t, c, base, "startup"); e == "" {
		t.Fatal("unexported method callable")
	}
	st := s.GetSettings()
	st.RemotePass, st.RemoteOn = "hacked-pass", false
	st.Theme = "light"
	_, _ = rcall(t, c, base, "SaveSettings", st)
	now := s.GetSettings()
	if now.RemotePass != "secret-123" || !now.RemoteOn {
		t.Fatal("remote settings changed from remote")
	}
	if !remote.Status().Running {
		t.Fatal("remote server stopped")
	}

	emitEvent(nil, "profile:exit", "abc")
	select {
	case ev := <-evs:
		if !strings.Contains(ev, `"profile:exit"`) {
			t.Fatalf("event %s", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
	}
}
