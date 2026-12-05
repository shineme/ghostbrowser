package main

import (
	"context"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ---- NexBrowser kernel (nexcore.go) bindings ----

// NexKernelState lists local kernels only (fast, no network).
func (a *App) NexKernelState() NexKernelState {
	return a.store.nexState(context.Background(), false)
}

// NexKernelRefresh also reads NexBrowser's update manifest (downloadable / upgradable / mandatory line).
func (a *App) NexKernelRefresh() NexKernelState {
	nexMgr.manager(a.store.GetSettings()).InvalidateCache()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return a.store.nexState(ctx, true)
}

// NexKernelDownload installs one kernel; progress arrives as "nex:kernel" events.
func (a *App) NexKernelDownload(coreType, major string) (NexProgress, error) {
	nexMgr.mu.Lock()
	if nexMgr.emit == nil {
		nexMgr.emit = func(p NexProgress) {
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, "nex:kernel", p)
			}
		}
	}
	nexMgr.mu.Unlock()
	p, err := a.store.nexDownload(coreType, major)
	a.store.auditNamed("ui", "nex.kernel.download", "", coreType+"/"+major, err, "")
	return p, err
}

func (a *App) NexKernelCancel() { a.store.nexCancel() }

func (a *App) NexKernelDelete(coreType, major string) error {
	err := a.store.nexDelete(coreType, major)
	a.store.auditNamed("ui", "nex.kernel.delete", "", coreType+"/"+major, err, "")
	return err
}

// NexChooseRuntime opens a folder picker for the nex-runtime directory.
func (a *App) NexChooseRuntime() (string, error) {
	return wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{Title: "选择 nex-runtime 目录（含 core-libs）"})
}

// NexGPUs is the GPU pool for the NexBrowser kernel's GPU picker.
func (a *App) NexGPUs() []NexGPU { return a.store.nexGPUs() }

// NexFingerprint makes a fresh fingerprint for a NexBrowser profile.
func (a *App) NexFingerprint(devType, osName string) Fingerprint {
	return a.store.nexFingerprint(devType, osName)
}

// PreviewLaunchArgs returns the exact kernel command line (nothing is started).
func (a *App) PreviewLaunchArgs(p Profile) ([]string, error) { return a.store.PreviewLaunchArgs(p) }
