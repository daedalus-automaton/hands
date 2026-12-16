// Package config loads hands's provider-only YAML configuration
// (~/.config/hands/config.yaml, §4). Roles, task prompts, verdict policy,
// and serve settings are not config: they ride the Request or live with the
// caller (R2, R3, R7).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// DefaultWarnFrac is the built-in budget warning threshold (§2.5) used when
// run.warn_frac is left at zero.
const DefaultWarnFrac = 0.70

// DefaultCompactFrac is the built-in compaction threshold (§5.2) used when
// run.compact_frac is left at zero; compaction is on by default and 1.0 is
// the off state — never compact before the refusal.
const DefaultCompactFrac = 0.95

// Config is the whole file. Provider is required; Context and Run may be
// absent and keep their zero defaults.
type Config struct {
	Provider Provider `yaml:"provider"`
	Context  Context  `yaml:"context"`
	Run      Run      `yaml:"run"`
}

// Provider carries the wire knobs (§4). Every knob listed is meaningful on
// both wires; the per-wire-knob rule — a knob that only makes sense on one
// wire is a load error when set on the other — is enforced by strict
// decoding: any field outside this struct is rejected as unknown, so a
// one-wire knob, a typo, or a pruned block never loads silently. The
// three thinking fields below are the ruled exception, carried flat on the
// provider (§4 per-format thinking values) with the one-wire rule upheld
// at provider.New: set on the anthropic face, they refuse to build a wire.
// The Sampler block rides the same refusal but not the file: its ruled
// transport is the round's --sampler args (D1, 2026-11-12), so its keys
// are yaml-invisible and land here from the CLI fold only.
type Provider struct {
	Type               string         `yaml:"type"` // anthropic | openai — required, no silent default
	URL                string         `yaml:"url"`
	Key                string         `yaml:"key"`
	Model              string         `yaml:"model"`
	TimeoutMS          int64          `yaml:"timeout_ms"`        // per-read body idle; unset = unlimited
	HeaderTimeoutMS    *int64         `yaml:"header_timeout_ms"` // header-phase clock (connect, request write, header wait); unset = 300s default; explicit <= 0 = unlimited
	ContextTokens      int64          `yaml:"context_tokens"`    // sizing knob for window preflight
	MaxOutputTokens    int64          `yaml:"max_output_tokens"`
	Thinking           string         `yaml:"thinking"`             // on | off | "" (provider default); mapped per wire
	ReasoningEffort    string         `yaml:"reasoning_effort"`     // openai face: the effort dial; "" = the thinking derivation
	EnableThinking     *bool          `yaml:"enable_thinking"`      // openai face: top-level qwen-stack toggle; unset omits the field
	ChatTemplateKwargs map[string]any `yaml:"chat_template_kwargs"` // openai face: vLLM extra-body map, merged verbatim
	Sampler            Sampler        `yaml:"-"`                    // openai face: set by hands round's --sampler args, never the file
}

// Sampler is the closed set of per-request sampler knobs the openai face
// carries, under the serving stack's own field names (never renamed or
// normalized). Every knob is a pointer: nil stays out of the request body
// entirely — the provider's baked defaults apply — while a set knob rides
// even at an explicit zero.
type Sampler struct {
	Temperature           *float64
	TopP                  *float64
	TopK                  *int
	MinP                  *float64
	Seed                  *int
	FrequencyPenalty      *float64
	PresencePenalty       *float64
	RepetitionPenalty     *float64
	RepetitionContextSize *int
	NoRepeatNgramSize     *int
	NgramWindow           *int
	XTCProbability        *float64
	XTCThreshold          *float64
}

// Context is the pre-fill scope that is configurable (§2.9, D6): only the
// import list lives here; global and local context files are read from
// their fixed locations, never listed.
type Context struct {
	Import []string `yaml:"import"` // CLI names whose global context embeds read-only
}

// Run carries round defaults (§2.5). There are no budget caps in config:
// the request's MaxTokens is the only cap, opt-in.
type Run struct {
	WarnFrac    float64 `yaml:"warn_frac"`    // budget warning threshold into the loop; 0 = DefaultWarnFrac
	CompactFrac float64 `yaml:"compact_frac"` // context fraction that compacts before a request (§5.2); 0 = DefaultCompactFrac, 1.0 = off
}

// DefaultPath is the config file's fixed home (§4).
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "hands", "config.yaml"), nil
}

// Load reads and validates the YAML file at path. Loading is strict:
// unknown fields anywhere in the file are load errors, and the file loads
// whole or not at all.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var c Config
	// An empty file decodes to the zero Config; validate reports the
	// missing provider.type rather than a cryptic io.EOF.
	if err := decodeOne(dec, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	c.applyDefaults()
	return c, nil
}

// decodeOne decodes exactly the first YAML document of the stream into
// out. An empty stream leaves out untouched; malformed YAML is an error,
// never silently ignored.
func decodeOne(dec *yaml.Decoder, out any) error {
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return noMoreDocs(dec)
}

// noMoreDocs rejects anything after the first document: a second Decode
// would silently ignore it.
func noMoreDocs(dec *yaml.Decoder) error {
	err := dec.Decode(new(any))
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("multi-document YAML is not supported")
}

func (c *Config) applyDefaults() {
	if c.Run.WarnFrac == 0 {
		c.Run.WarnFrac = DefaultWarnFrac
	}
	if c.Run.CompactFrac == 0 {
		c.Run.CompactFrac = DefaultCompactFrac
	}
}

func (c Config) validate() error {
	switch c.Provider.Type {
	case "anthropic", "openai":
	default:
		return fmt.Errorf("provider.type: must be anthropic or openai, got %q", c.Provider.Type)
	}
	switch c.Provider.Thinking {
	case "", "on", "off":
	default:
		return fmt.Errorf("provider.thinking: must be on, off, or empty, got %q", c.Provider.Thinking)
	}
	if math.IsNaN(c.Run.WarnFrac) || c.Run.WarnFrac < 0 || c.Run.WarnFrac > 1 {
		return fmt.Errorf("run.warn_frac: must be within [0, 1], got %v", c.Run.WarnFrac)
	}
	if math.IsNaN(c.Run.CompactFrac) || c.Run.CompactFrac < 0 || c.Run.CompactFrac > 1 {
		return fmt.Errorf("run.compact_frac: must be within [0, 1] (1.0 = off), got %v", c.Run.CompactFrac)
	}
	return nil
}
