package builtin

import (
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/plugins/builtin/claude"
	"github.com/meimingqi222/polywire/plugins/builtin/codebuddy"
	"github.com/meimingqi222/polywire/plugins/builtin/codex"
	"github.com/meimingqi222/polywire/plugins/builtin/compat"
	"github.com/meimingqi222/polywire/plugins/builtin/copilot"
	"github.com/meimingqi222/polywire/plugins/builtin/gemini"
	"github.com/meimingqi222/polywire/plugins/builtin/kimi"
	"github.com/meimingqi222/polywire/plugins/builtin/minimax"
	"github.com/meimingqi222/polywire/plugins/builtin/opencodezen"
	"github.com/meimingqi222/polywire/plugins/builtin/qoder"
	"github.com/meimingqi222/polywire/plugins/builtin/wave2"
	"github.com/meimingqi222/polywire/plugins/builtin/workbuddy"
	"github.com/meimingqi222/polywire/plugins/builtin/xai"
)

// RegisterAll registers all 28 Track 1 compile-time builtin Go plugins:
//   - 4 compatible protocol plugins (openai, openai-responses, anthropic, gemini)
//   - 1 opencode-zen-free lane
//   - 7 Wave 1 flagship native providers (copilot, codex, claude, xai, gemini, kimi, minimax)
//   - 15 Wave 2-3 native providers (commandcode-plan, factory, fireworks-nexus, dimagent,
//     openkodo, codebuff, stepfun, raccoon, meoo, zed, omp-pass, astudio, zcode,
//     codebuddy/codebuddy-cn, workbuddy, qoder/qoder-cn).
//
// Note: mimo, antigravity, and lobsterai are intentionally excluded (obsolete / ban risk).
func RegisterAll(bus *pluginbus.Registry) error {
	if err := compat.RegisterAll(bus); err != nil {
		return err
	}
	if err := wave2.RegisterAll(bus); err != nil {
		return err
	}
	for _, p := range []pluginbus.ProviderPlugin{
		copilot.New(),
		codex.New(),
		claude.New(),
		xai.New(),
		gemini.New(),
		kimi.New(),
		minimax.New(),
		opencodezen.New(),
		codebuddy.New(),
		workbuddy.New(),
		qoder.New(),
	} {
		if err := bus.Register(p); err != nil {
			return err
		}
	}
	return nil
}
