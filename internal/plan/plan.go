// Package plan reads a Terraform or OpenTofu plan in JSON form
// (the output of "terraform show -json <planfile>").
package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Plan is the subset of the plan JSON format that the estimator uses.
type Plan struct {
	FormatVersion    string           `json:"format_version"`
	TerraformVersion string           `json:"terraform_version"`
	ResourceChanges  []ResourceChange `json:"resource_changes"`
	Configuration    Configuration    `json:"configuration"`

	configIndex map[string]ConfigResource // key: config address, for example "module.a.scaleway_lb.main"
}

// ResourceChange is one entry of "resource_changes".
type ResourceChange struct {
	Address       string `json:"address"`
	ModuleAddress string `json:"module_address"`
	Mode          string `json:"mode"`
	Type          string `json:"type"`
	Name          string `json:"name"`
	ProviderName  string `json:"provider_name"`
	Change        Change `json:"change"`
}

// Change holds the values before and after the change.
type Change struct {
	Actions      []string        `json:"actions"`
	Before       json.RawMessage `json:"before"`
	After        json.RawMessage `json:"after"`
	AfterUnknown json.RawMessage `json:"after_unknown"`
}

// Configuration is the "configuration" part of the plan.
type Configuration struct {
	ProviderConfig map[string]ProviderConfig `json:"provider_config"`
	RootModule     ConfigModule              `json:"root_module"`
}

// ProviderConfig is one provider block.
type ProviderConfig struct {
	Name          string                     `json:"name"`
	FullName      string                     `json:"full_name"`
	Alias         string                     `json:"alias"`
	ModuleAddress string                     `json:"module_address"`
	Expressions   map[string]json.RawMessage `json:"expressions"`
}

// ConfigModule is a module in the configuration.
type ConfigModule struct {
	Resources   []ConfigResource      `json:"resources"`
	ModuleCalls map[string]ModuleCall `json:"module_calls"`
}

// ModuleCall is a "module" block.
type ModuleCall struct {
	Module ConfigModule `json:"module"`
}

// ConfigResource is a resource block in the configuration.
type ConfigResource struct {
	Address           string                     `json:"address"`
	Mode              string                     `json:"mode"`
	Type              string                     `json:"type"`
	Name              string                     `json:"name"`
	ProviderConfigKey string                     `json:"provider_config_key"`
	Expressions       map[string]json.RawMessage `json:"expressions"`
}

// Expression is a configuration expression: a constant or references.
type Expression struct {
	ConstantValue json.RawMessage `json:"constant_value"`
	References    []string        `json:"references"`
}

// Read parses plan JSON from r.
func Read(r io.Reader) (*Plan, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse parses plan JSON.
func Parse(b []byte) (*Plan, error) {
	var p Plan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("decode plan JSON: %w", err)
	}
	if p.FormatVersion == "" && p.ResourceChanges == nil {
		return nil, fmt.Errorf("the input is not a Terraform plan in JSON form (no format_version, no resource_changes)")
	}
	p.buildIndex()
	return &p, nil
}

// LooksLikeJSON reports if the data starts with "{".
func LooksLikeJSON(b []byte) bool {
	b = bytes.TrimLeft(b, " \t\r\n\ufeff")
	return len(b) > 0 && b[0] == '{'
}

// ShowJSON runs "<bin> show -json <planfile>" and returns the output.
// When bin is empty, it uses terraform, then tofu.
func ShowJSON(bin, dir, planFile string) ([]byte, error) {
	if bin == "" {
		for _, cand := range []string{"terraform", "tofu"} {
			if _, err := exec.LookPath(cand); err == nil {
				bin = cand
				break
			}
		}
		if bin == "" {
			return nil, fmt.Errorf("the plan is a binary plan file, and neither terraform nor tofu is in PATH; run \"terraform show -json %s > plan.json\" and pass plan.json", planFile)
		}
	}
	args := []string{}
	if dir != "" {
		args = append(args, "-chdir="+dir)
	}
	args = append(args, "show", "-json", planFile)
	cmd := exec.Command(bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s show -json %s: %v: %s", bin, planFile, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// LoadFile reads a JSON plan, or converts a binary plan with terraform/tofu.
// The path "-" means standard input.
func LoadFile(path, bin, dir string) (*Plan, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	if !LooksLikeJSON(b) {
		if path == "-" {
			return nil, fmt.Errorf("standard input is not JSON; pipe the output of \"terraform show -json <planfile>\"")
		}
		b, err = ShowJSON(bin, dir, path)
		if err != nil {
			return nil, err
		}
	}
	return Parse(b)
}

var indexRe = regexp.MustCompile(`\[[^\]]*\]`)

// ConfigAddress removes instance keys: module.a["x"].scaleway_lb.b[0] gives module.a.scaleway_lb.b.
func ConfigAddress(addr string) string { return indexRe.ReplaceAllString(addr, "") }

// ModulePrefix returns the module part of a resource address with a final dot, or "".
func (rc *ResourceChange) ModulePrefix() string {
	if rc.ModuleAddress == "" {
		return ""
	}
	return ConfigAddress(rc.ModuleAddress) + "."
}

func (p *Plan) buildIndex() {
	p.configIndex = map[string]ConfigResource{}
	var walk func(prefix string, m ConfigModule)
	walk = func(prefix string, m ConfigModule) {
		for _, r := range m.Resources {
			p.configIndex[prefix+r.Address] = r
		}
		for name, call := range m.ModuleCalls {
			walk(prefix+"module."+name+".", call.Module)
		}
	}
	walk("", p.Configuration.RootModule)
}

// ConfigFor returns the configuration block of a resource change.
func (p *Plan) ConfigFor(rc *ResourceChange) (ConfigResource, bool) {
	r, ok := p.configIndex[ConfigAddress(rc.Address)]
	return r, ok
}

// References returns the resource addresses (in config form, with module
// prefix) that an attribute of a resource refers to.
func (p *Plan) References(rc *ResourceChange, attr string) []string {
	cr, ok := p.ConfigFor(rc)
	if !ok {
		return nil
	}
	raw, ok := cr.Expressions[attr]
	if !ok {
		return nil
	}
	var e Expression
	if json.Unmarshal(raw, &e) != nil {
		return nil
	}
	var out []string
	for _, ref := range e.References {
		ref = ConfigAddress(ref)
		// "scaleway_rdb_instance.db.id" -> "scaleway_rdb_instance.db"
		parts := strings.Split(ref, ".")
		if len(parts) >= 2 && strings.HasPrefix(parts[0], "scaleway_") {
			out = append(out, rc.ModulePrefix()+parts[0]+"."+parts[1])
		}
	}
	return out
}

// ProviderDefault returns a constant provider argument (for example "zone")
// for the provider block a resource uses, or "".
func (p *Plan) ProviderDefault(rc *ResourceChange, name string) string {
	key := "scaleway"
	if cr, ok := p.ConfigFor(rc); ok && cr.ProviderConfigKey != "" {
		key = cr.ProviderConfigKey
	}
	for _, k := range []string{key, "scaleway"} {
		pc, ok := p.Configuration.ProviderConfig[k]
		if !ok {
			continue
		}
		raw, ok := pc.Expressions[name]
		if !ok {
			continue
		}
		var e Expression
		if json.Unmarshal(raw, &e) != nil || len(e.ConstantValue) == 0 {
			continue
		}
		var s string
		if json.Unmarshal(e.ConstantValue, &s) == nil && s != "" {
			return s
		}
	}
	return ""
}
