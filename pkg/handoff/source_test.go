package handoff

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type fakeCDPCall struct {
	Method string
	Params json.RawMessage
}

type fakeSourceTab struct{ id, url string }

// fakeSourceBrowser is a source browser's CDP endpoint with several tabs. It
// records what each tab is asked to do.
type fakeSourceBrowser struct {
	server *httptest.Server
	tabs   []fakeSourceTab

	mu            sync.Mutex
	calls         map[string][]fakeCDPCall // tab id -> calls
	rejectCookie  string                   // cookie name Network.setCookie rejects
	storageResult string                   // value of the storage script
}

func newFakeSourceBrowser(t *testing.T, tabs ...fakeSourceTab) *fakeSourceBrowser {
	t.Helper()
	f := &fakeSourceBrowser{tabs: tabs, calls: map[string][]fakeCDPCall{}, storageResult: storageApplied}
	mux := http.NewServeMux()
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		list := make([]sourcePageTarget, 0, len(f.tabs))
		for _, tab := range f.tabs {
			list = append(list, sourcePageTarget{
				ID: tab.id, Type: "page", URL: tab.url,
				WebSocketDebuggerURL: "ws" + strings.TrimPrefix(f.server.URL, "http") + "/devtools/page/" + tab.id,
			})
		}
		_ = json.NewEncoder(w).Encode(list)
	})
	upgrader := websocket.Upgrader{}
	mux.HandleFunc("/devtools/page/", func(w http.ResponseWriter, r *http.Request) {
		tabID := strings.TrimPrefix(r.URL.Path, "/devtools/page/")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			reply := map[string]any{"id": req.ID}
			if result := f.handle(tabID, req.Method, req.Params); result != nil {
				reply["result"] = result
			} else {
				reply["error"] = map[string]any{"code": -32602, "message": "Sanitizing cookie failed"}
			}
			_ = conn.WriteJSON(reply)
		}
	})
	return f
}

// handle returns the CDP result, or nil to send an error.
func (f *fakeSourceBrowser) handle(tabID, method string, params json.RawMessage) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[tabID] = append(f.calls[tabID], fakeCDPCall{Method: method, Params: params})
	switch method {
	case "Network.setCookie":
		var cookie struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(params, &cookie)
		if cookie.Name == f.rejectCookie {
			return nil
		}
		return map[string]any{"success": true}
	case "Runtime.evaluate":
		var p struct {
			Expression string `json:"expression"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Expression == sourceStorageExpr {
			state, _ := json.Marshal(
				sourceStorageState{Origin: "https://shop.example.test", LS: map[string]string{"a": "b"}},
			)
			return map[string]any{"result": map[string]any{"type": "string", "value": string(state)}}
		}
		return map[string]any{"result": map[string]any{"type": "string", "value": f.storageResult}}
	case "Network.getCookies":
		return map[string]any{"cookies": []map[string]any{{
			"name": "c", "value": "v", "domain": "shop.example.test", "path": "/",
		}}}
	}
	return map[string]any{}
}

func (f *fakeSourceBrowser) callsOn(tabID string) []fakeCDPCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCDPCall(nil), f.calls[tabID]...)
}

func sessionState() *SourceState {
	return &SourceState{
		Cookies: []json.RawMessage{
			json.RawMessage(`{"name":"good","value":"1","domain":"shop.example.test","path":"/"}`),
			json.RawMessage(`{"name":"bad","value":"2","domain":"shop.example.test","path":"/"}`),
		},
		StorageScript: buildStorageScript(sourceStorageState{
			Origin: "https://shop.example.test", LS: map[string]string{"auth": "yes"},
		}),
	}
}

func TestReadSourceStateRecordsTheTab(t *testing.T) {
	src := newFakeSourceBrowser(t, fakeSourceTab{"tab-2", "https://shop.example.test/cart"})
	state, err := ReadSourceState(context.Background(), src.server.URL)
	if err != nil {
		t.Fatalf("ReadSourceState() error = %v", err)
	}
	if state.TargetID != "tab-2" {
		t.Fatalf("TargetID = %q, want tab-2", state.TargetID)
	}
}

// The agent may open or activate another tab during a handoff, and /json/list
// lists the most recently active tab first. State must go back to the tab it
// was read from.
func TestApplySourceStateWritesToTheOriginalTab(t *testing.T) {
	src := newFakeSourceBrowser(t,
		fakeSourceTab{"tab-2", "https://other.example.test/"},
		fakeSourceTab{"tab-1", "https://shop.example.test/checkout"},
	)
	if err := ApplySourceState(context.Background(), src.server.URL, "tab-1", sessionState()); err != nil {
		t.Fatalf("ApplySourceState() error = %v", err)
	}
	if got := len(src.callsOn("tab-2")); got != 0 {
		t.Fatalf("the newer tab received %d calls, want none", got)
	}
	cookies := 0
	for _, call := range src.callsOn("tab-1") {
		if call.Method == "Network.setCookie" {
			cookies++
		}
	}
	if cookies != 2 {
		t.Fatalf("original tab got %d cookies, want 2", cookies)
	}
}

func TestApplySourceStateFailsWhenTheSourceTabIsGone(t *testing.T) {
	src := newFakeSourceBrowser(t, fakeSourceTab{"tab-2", "https://shop.example.test/"})
	err := ApplySourceState(context.Background(), src.server.URL, "tab-1", sessionState())
	if err == nil || !strings.Contains(err.Error(), "no longer open") {
		t.Fatalf("error = %v, want the source tab to be reported closed", err)
	}
	if got := len(src.callsOn("tab-2")); got != 0 {
		t.Fatalf("a different tab received %d calls", got)
	}
}

func TestApplySourceStateReportsPartialFailure(t *testing.T) {
	src := newFakeSourceBrowser(t, fakeSourceTab{"tab-1", "https://idp.example.test/done"})
	src.rejectCookie = "bad"
	src.storageResult = storageOriginMismatch
	err := ApplySourceState(context.Background(), src.server.URL, "tab-1", sessionState())
	if err == nil {
		t.Fatal("ApplySourceState() hid a partial failure")
	}
	for _, want := range []string{"1 of 2 cookies", "different origin"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	// One rejected cookie must not stop the others.
	applied := 0
	for _, call := range src.callsOn("tab-1") {
		if call.Method == "Network.setCookie" && strings.Contains(string(call.Params), `"good"`) {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("the valid cookie was applied %d times, want 1", applied)
	}
}

func TestApplySourceStateReportsStorageWriteFailure(t *testing.T) {
	src := newFakeSourceBrowser(t, fakeSourceTab{"tab-1", "https://shop.example.test/"})
	src.storageResult = storageWriteFailed
	state := sessionState()
	state.Cookies = nil
	err := ApplySourceState(context.Background(), src.server.URL, "tab-1", state)
	if err == nil || !strings.Contains(err.Error(), "could not be written") {
		t.Fatalf("error = %v, want a storage write failure", err)
	}
}

// Every handoff makes several loopback HTTP calls to the long-lived source
// browser. They must not leave pooled connections (and their goroutines)
// behind.
func TestListSourceTargetsDoesNotLeaveConnectionsOpen(t *testing.T) {
	var mu sync.Mutex
	open := map[net.Conn]bool{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	}))
	server.Config.ConnState = func(c net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		if state == http.StateClosed || state == http.StateHijacked {
			delete(open, c)
		} else {
			open[c] = true
		}
	}
	server.Start()
	defer server.Close()

	for i := 0; i < 5; i++ {
		if _, err := listSourceTargets(context.Background(), server.URL); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(open)
		mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections still open after the calls finished", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
