package core

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"sync"

	"core/mitm"
	"core/script"

	"github.com/metacubex/mihomo/constant"
)

type mitmRuntime struct {
	mu        sync.Mutex
	authority *mitm.Authority
	store     *mitm.Store
	engine    *mitm.Engine
	scripts   *script.Snapshot
}

var mitmState = mitmRuntime{store: mitm.NewStore(), engine: mitm.Compile(mitm.Rules{})}

func initMitm(homeDir string) {
	authority := mitm.NewAuthority(filepath.Join(homeDir, "mitm"))
	if err := authority.Load(); err != nil {
		logError("mitm CA: %v", err)
	}
	mitmState.mu.Lock()
	mitmState.authority = authority
	mitmState.mu.Unlock()
}

func mitmAuthority() *mitm.Authority {
	mitmState.mu.Lock()
	defer mitmState.mu.Unlock()
	if mitmState.authority == nil {
		initMitmLocked(constant.Path.HomeDir())
	}
	return mitmState.authority
}

func initMitmLocked(homeDir string) {
	mitmState.authority = mitm.NewAuthority(filepath.Join(homeDir, "mitm"))
	_ = mitmState.authority.Load()
}

func setMitmRules(rules mitm.Rules) {
	engine := mitm.Compile(rules)
	snapshot := script.Compile(rules.Script, scriptResourceDir(), scriptExecutionEnabled.Load())
	mitmState.mu.Lock()
	mitmState.engine = engine
	mitmState.scripts = snapshot
	mitmState.mu.Unlock()
	// Publishing outside mitmState.mu: the scheduler's first event runs can
	// synchronously re-enter mitmScripts(), which takes the same lock.
	scriptScheduler.Publish(snapshot, engineStartedForScripts.Swap(false))
}

func mitmEngine() *mitm.Engine {
	mitmState.mu.Lock()
	defer mitmState.mu.Unlock()
	if mitmState.engine == nil {
		mitmState.engine = mitm.Compile(mitm.Rules{})
	}
	return mitmState.engine
}

type mitmIssueParams struct {
	Host string `json:"host"`
}

type mitmExchangesParams struct {
	ID string `json:"id"`
}

type mitmQueryParams struct {
	Before *int `json:"before,omitempty"`
	Since  *int `json:"since,omitempty"`
	Limit  int  `json:"limit"`
}

type mitmExchangeParams struct {
	ID int `json:"id"`
}

type mitmBodyParams struct {
	ID       int  `json:"id"`
	Response bool `json:"response"`
}

type mitmTranscodeCharsetParams struct {
	Data  string `json:"data"`
	Label string `json:"label"`
	Lossy bool   `json:"lossy"`
}

type mitmTranscodeCharsetResult struct {
	Data string `json:"data"`
}

type mitmScriptParams struct {
	Name string `json:"name"`
}

func handleGetMitmCertificate() *mitm.Certificate {
	return mitmAuthority().Current()
}

func handleGenerateMitmCertificate() (*mitm.Certificate, error) {
	cert, err := mitmAuthority().Generate()
	if err == nil {
		loadMitmConfig()
	}
	return cert, err
}

func handleValidateMitm(rules mitm.Rules) map[string][]mitm.Issue {
	issues := mitm.Validate(rules)
	setMitmRules(rules)
	return issues
}

func handleIssueMitmCertificate(params mitmIssueParams) (string, error) {
	if params.Host == "" {
		return "", errors.New("missing host")
	}
	return mitmAuthority().Issue(params.Host)
}

func handleMitmExchanges(params mitmExchangesParams) mitm.ExchangeList {
	return mitmState.store.ForConnection(params.ID)
}

func handleMitmQuery(params mitmQueryParams) mitm.QueryPage {
	return mitmState.store.Query(params.Before, params.Since, params.Limit)
}

func handleMitmExchange(params mitmExchangeParams) *mitm.Exchange {
	return mitmState.store.Get(params.ID)
}

func handleMitmBody(params mitmBodyParams) *mitm.Body {
	return mitmState.store.Body(params.ID, params.Response)
}

func handleMitmTranscodeCharset(params mitmTranscodeCharsetParams) mitmTranscodeCharsetResult {
	data, err := base64.StdEncoding.DecodeString(params.Data)
	if err != nil {
		return mitmTranscodeCharsetResult{}
	}
	utf8 := mitm.TranscodeCharset(data, params.Label, params.Lossy)
	if utf8 == nil {
		return mitmTranscodeCharsetResult{}
	}
	return mitmTranscodeCharsetResult{Data: base64.StdEncoding.EncodeToString(utf8)}
}

func handleMitmCapture(on bool) {
	mitmState.store.SetCapture(on)
}
