package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// 实时预览墙: a low-rate JPEG snapshot of each running window's active tab, so
// several environments can be watched from the app without switching
// windows. Clicking a tile brings that window to the front.

type LiveFrame struct {
	ID    string `json:"id"`
	Data  string `json:"data"` // data:image/jpeg;base64,…
	URL   string `json:"url"`
	Title string `json:"title"`
	Error string `json:"error,omitempty"`
	At    int64  `json:"at"`
}

func activePage(port int) (ws, url, title string, err error) {
	resp, err := localHTTP.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", port))
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	var list []struct {
		Type, URL, Title     string
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return "", "", "", err
	}
	for _, t := range list { // /json/list is most-recently-activated first
		if t.Type == "page" && t.WebSocketDebuggerURL != "" && !strings.HasPrefix(t.URL, "devtools://") && !strings.HasPrefix(t.URL, "chrome-extension://") {
			return t.WebSocketDebuggerURL, t.URL, t.Title, nil
		}
	}
	return "", "", "", errors.New("没有打开的标签页")
}

func liveCapture(ws string, quality int) (string, error) {
	d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	c, _, err := d.Dial(ws, nil)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
	if err := c.WriteJSON(map[string]any{"id": 1, "method": "Page.captureScreenshot", "params": map[string]any{"format": "jpeg", "quality": quality, "optimizeForSpeed": true}}); err != nil {
		return "", err
	}
	for {
		var m struct {
			ID     int `json:"id"`
			Result struct {
				Data string `json:"data"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := c.ReadJSON(&m); err != nil {
			return "", errors.New("窗口没有响应（可能已最小化）")
		}
		if m.ID == 1 {
			if m.Error != nil {
				return "", errors.New(m.Error.Message)
			}
			return "data:image/jpeg;base64," + m.Result.Data, nil
		}
	}
}

// LiveSnapshots returns one frame per running environment in ids.
func (a *App) LiveSnapshots(ids []string) []LiveFrame {
	out := make([]LiveFrame, len(ids))
	done := make(chan struct{}, len(ids))
	for i, id := range ids {
		go func(i int, id string) {
			defer func() { done <- struct{}{} }()
			f := LiveFrame{ID: id, At: time.Now().UnixMilli()}
			rs, ok := runReg.get(id)
			switch {
			case !ok:
				f.Error = "未运行"
			case rs.DebugPort == 0:
				f.Error = "这个内核不支持预览"
			case rs.Kernel == "firefox":
				var err error
				if f.Data, err = ffThumb(id, 45); err != nil {
					f.Error = err.Error()
				}
			default:
				ws, u, t, err := activePage(rs.DebugPort)
				if err != nil {
					f.Error = err.Error()
					break
				}
				f.URL, f.Title = u, t
				if f.Data, err = liveCapture(ws, 45); err != nil {
					f.Error = err.Error()
				}
			}
			out[i] = f
		}(i, id)
	}
	for range ids {
		<-done
	}
	return out
}
