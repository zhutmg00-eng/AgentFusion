package catalog

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var manual = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,199}$`)

func Manual(config Config, id string) (Obj, error) {
	cfg, e := Normalize(config)
	if e != nil {
		return nil, e
	}
	u, _ := url.Parse(cfg.Base)
	if !manual.MatchString(id) || cfg.Key != "" && strings.Contains(id, cfg.Key) || cfg.Key == "" && !loop(u) {
		return nil, errors.New("invalid manual registration")
	}
	if strings.HasPrefix(cfg.Provider, "opencode") {
		return nil, errors.New("manual OpenCode protocol requires catalog verification")
	}
	m := metadata(id, Obj{}, cfg.Key)
	m["index"] = 0
	m["source"] = "manual"
	m["provider"] = "magpie"
	m["api"] = "openai-completions"
	m["baseUrl"] = cfg.Base
	if cfg.Provider == "custom" && loop(u) && cfg.Key == "" && strings.HasPrefix(id, "zcode/") {
		m["api"] = "anthropic-messages"
		m["baseUrl"] = u.Scheme + "://" + u.Host
	}
	applyCompatibility(m, cfg, u, id)
	return m, nil
}
