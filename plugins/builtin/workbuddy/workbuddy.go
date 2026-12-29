// Package workbuddy exposes Tencent's international WorkBuddy service
// (workbuddy.ai) as a first-class provider. Its wire protocol and OAuth flow
// are identical to CodeBuddy, so the transport is reused from the codebuddy
// package and only the manifest identity/protocol are overridden.
package workbuddy

import (
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/plugins/builtin/codebuddy"
)

type Plugin struct {
	*codebuddy.Plugin
}

func New() pluginbus.ProviderPlugin {
	return &Plugin{Plugin: codebuddy.New().(*codebuddy.Plugin)}
}

func (p *Plugin) Manifest() pluginbus.PluginManifest {
	m := p.Plugin.Manifest()
	m.ID = "workbuddy"
	m.Version = "1.0.0"
	m.DisplayName = "WorkBuddy"
	m.Category = "domestic"
	m.Protocols = []string{"workbuddy-native"}
	m.AuthFlows = []pluginbus.AuthFlowSpec{
		{Type: "device_flow", Label: "浏览器 OAuth 授权"},
		{Type: "api_key", Label: "WorkBuddy JWT / API Key"},
	}
	return m
}
