package core

import (
	"os"

	"core/mitm"

	"go.yaml.in/yaml/v3"
)

// loadMitmConfig reads the section the host writes into config.yaml. The
// section is not part of mihomo's RawConfig, so it is decoded separately.
func loadMitmConfig() {
	buf, err := os.ReadFile(runningConfigPath())
	if err != nil {
		mitmIntercept.Store(false)
		return
	}
	var root map[string]any
	if err := yaml.Unmarshal(buf, &root); err != nil {
		mitmIntercept.Store(false)
		return
	}
	section, ok := root["mitm"].(map[string]any)
	if !ok {
		setMitmRules(mitm.Rules{})
		mitmIntercept.Store(false)
		return
	}
	var rules mitm.Rules
	assign := func(key string, dst *[]string) {
		items, ok := section[key].([]any)
		if !ok {
			return
		}
		for _, item := range items {
			if line, ok := item.(string); ok {
				*dst = append(*dst, line)
			}
		}
	}
	assign("hostname", &rules.Hostname)
	assign("url-rewrite", &rules.URLRewrite)
	assign("header-rewrite", &rules.HeaderRewrite)
	assign("body-rewrite", &rules.BodyRewrite)
	assign("map-local", &rules.MapLocal)
	assign("request-body-mock", &rules.RequestBodyMock)
	assign("client-source-address", &rules.ClientSourceAddress)
	assign("skip-server-cert-verify-hostname", &rules.SkipVerifyHostname)
	assign("script", &rules.Script)
	// The authorization gate defaults to on; only an explicit false closes
	// it. It must be set before setMitmRules compiles the snapshot.
	scriptable, ok := section["script-enable"].(bool)
	scriptExecutionEnabled.Store(!ok || scriptable)
	setMitmRules(rules)

	enable, _ := section["enable"].(bool)
	decrypt, _ := section["decrypt-tls"].(bool)
	mitmIntercept.Store((enable || decrypt) && mitmAuthority().Current() != nil)
}
