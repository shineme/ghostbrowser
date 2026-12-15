package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// SyncTextResult mirrors the tab-action results the syncer dialog reports.
type SyncTextResult struct {
	Total  int      `json:"total"`
	Done   int      `json:"done"`
	Failed []string `json:"failed"`
}

// SyncTypeText types into each window like a person, all windows at once.
// distinct: line i goes to window i (wrapping round), so accounts do not post
// identical copy; otherwise every window gets the whole text. selector ""
// types into the element that has focus in each window.
func (a *App) SyncTypeText(ids []string, text, selector string, distinct bool) (SyncTextResult, error) {
	res := SyncTextResult{Total: len(ids)}
	if len(ids) == 0 {
		return res, errors.New("请先选择窗口")
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return res, errors.New("请先填写要输入的内容")
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, id := range ids {
		body := strings.Join(lines, "\n")
		if distinct {
			body = lines[i%len(lines)]
		}
		wg.Add(1)
		go func(id, body string) {
			defer wg.Done()
			err := typeInto(id, body, selector)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.Failed = append(res.Failed, fmt.Sprintf("%s：%v", a.profileName(id), err))
			} else {
				res.Done++
			}
		}(id, body)
	}
	wg.Wait()
	a.store.auditNamed("ui", "syncer.type", "", fmt.Sprintf("%d 个窗口", len(ids)), nil, map[bool]string{true: "逐窗口分发", false: "相同文案"}[distinct])
	return res, nil
}

func typeInto(id, text, selector string) error {
	rs, ok := runReg.get(id)
	if !ok || !strings.HasPrefix(rs.WSURL, "ws") {
		return errors.New("窗口未运行或不支持")
	}
	drv, err := newCDPDriver(rs.WSURL)
	if err != nil {
		return err
	}
	defer drv.Close()
	d, ok := drv.(*cdpDriver)
	if !ok {
		return errors.New("不支持的浏览器连接")
	}
	sel := strings.TrimSpace(selector)
	if sel == "" {
		var found bool
		if err := d.eval(`(() => { document.querySelectorAll('[data-gb-focus]').forEach(e => e.removeAttribute('data-gb-focus'));
			let el = document.activeElement; while (el && el.shadowRoot && el.shadowRoot.activeElement) el = el.shadowRoot.activeElement;
			if (!el || el === document.body || !(el.isContentEditable || /^(INPUT|TEXTAREA)$/.test(el.tagName))) return false;
			el.setAttribute('data-gb-focus', '1'); return true; })()`, &found); err != nil {
			return err
		}
		if !found {
			return errors.New("当前没有获得焦点的输入框，请先点一下输入框或填写 CSS 选择器")
		}
		sel = `[data-gb-focus="1"]`
	}
	return d.HumanType(sel, text, false)
}
