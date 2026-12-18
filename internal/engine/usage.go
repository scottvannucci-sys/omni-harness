package engine

// Usage telemetry (v1.0): per model step, the engine tracks output tok/s
// (EMA over steps) and the calibrated context estimate (fixed overhead +
// history). Surfaces get it via Listener.Usage and, over IPC, the `usage`
// notification — additive to protocol v1 (clients may ignore it).

import (
	"time"

	hcontext "omni-harness/internal/context"
	"omni-harness/internal/provider"
)

// UsageInfo is one model step's telemetry snapshot.
type UsageInfo struct {
	ContextTokens int   // calibrated estimate of what the next request carried
	WindowTokens  int   // 0 when the endpoint reports no context length
	OutTokens     int   // this step's completion tokens
	DurationMS    int64 // stream wall time for this step
	TokPerSec     float64
}

// usageState accumulates the rolling display values.
type usageState struct {
	last      UsageInfo
	emaTokSec float64 // EMA over steps; 0 until the first measured step
}

// observe records one finished model step.
func (u *usageState) observe(ctxTokens, window, outTokens int, durationMS int64) UsageInfo {
	tps := 0.0
	if durationMS > 0 && outTokens > 0 {
		tps = float64(outTokens) * 1000 / float64(durationMS)
	}
	if tps > 0 {
		if u.emaTokSec == 0 {
			u.emaTokSec = tps
		} else {
			u.emaTokSec = u.emaTokSec*0.6 + tps*0.4
		}
	}
	u.last = UsageInfo{
		ContextTokens: ctxTokens,
		WindowTokens:  window,
		OutTokens:     outTokens,
		DurationMS:    durationMS,
		TokPerSec:     u.emaTokSec,
	}
	return u.last
}

// LastUsage returns the most recent step's telemetry (zero value before any).
func (e *Engine) LastUsage() UsageInfo {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	return e.usage.last
}

// observeStep is called from Run when a model step completes with usage.
func (e *Engine) observeStep(l Listener, system string, toolDefs []provider.ToolDef, msgs []provider.Message, meta *provider.Meta, stepStart time.Time) {
	if meta == nil {
		return
	}
	e.usageMu.Lock()
	info := e.usage.observe(
		e.contextEstimate(system, toolDefs, msgs),
		e.windowTokens,
		meta.OutputTokens,
		time.Since(stepStart).Milliseconds(),
	)
	e.usageMu.Unlock()
	if l != nil {
		l.Usage(info)
	}
}

// contextEstimate mirrors compactHistory's budget math: fixed wire overhead
// (system + tool defs) plus the calibrated message estimate.
func (e *Engine) contextEstimate(system string, toolDefs []provider.ToolDef, msgs []provider.Message) int {
	fixed := hcontext.MessageTokens(provider.Message{Role: provider.RoleSystem, Content: system})
	for _, d := range toolDefs {
		fixed += hcontext.MessageTokens(provider.Message{Role: provider.RoleUser, Content: d.Name + " " + d.Description + " " + string(d.Parameters)})
	}
	ratio := e.calibration().ratio()
	return e.calibration().estimate(ratio, hcontext.MessagesTokens(msgs)+fixed)
}
