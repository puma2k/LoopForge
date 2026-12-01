package domain

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type ScheduleParameter struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
}

// SharedScheduleVersion is an immutable, credential-free published definition.
type SharedScheduleVersion struct {
	ID                string                `json:"id"`
	Version           int                   `json:"version"`
	SourceProjectID   string                `json:"sourceProjectId"`
	SourceProjectName string                `json:"sourceProjectName"`
	SourceJobID       string                `json:"sourceJobId"`
	Name              string                `json:"name"`
	Description       string                `json:"description"`
	Prompt            string                `json:"prompt"`
	References        []AssistantReference  `json:"references,omitempty"`
	Assets            []SharedScheduleAsset `json:"assets,omitempty"`
	Model             string                `json:"model"`
	Cron              string                `json:"cron"`
	IntervalSec       int                   `json:"intervalSec"`
	Parameters        []ScheduleParameter   `json:"parameters"`
	ChangeNote        string                `json:"changeNote"`
	CreatedAt         time.Time             `json:"createdAt"`
}

// SharedScheduleAsset pins the ownership of one direct schedule reference.
// Nested dependencies remain governed by the referenced asset's own
// permission and resolution logic.
type SharedScheduleAsset struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

func (v SharedScheduleVersion) HasAsset(typ, id string) bool {
	for _, asset := range v.Assets {
		if asset.Type == typ && asset.ID == id {
			return true
		}
	}
	return false
}

var scheduleParameterName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,31}$`)
var scheduleParameterToken = regexp.MustCompile(`\{\{\s*params\.([^{}]+?)\s*\}\}`)

func (v SharedScheduleVersion) Validate() error {
	if strings.TrimSpace(v.Name) == "" || len(v.Name) > 255 || strings.TrimSpace(v.Prompt) == "" {
		return fmt.Errorf("Shared name and prompt are required; name is at most 255 bytes")
	}
	if len(v.Description) > 2000 || len(v.ChangeNote) > 1000 || len(v.Parameters) > 20 {
		return fmt.Errorf("Description, release notes, or parameter count exceeds the limit")
	}
	known := map[string]bool{}
	for _, p := range v.Parameters {
		if !scheduleParameterName.MatchString(p.Name) || known[p.Name] {
			return fmt.Errorf("Parameter names must be unique, start with a letter, and use letters, digits, or underscores: %s", p.Name)
		}
		if p.Label == "" || len(p.Label) > 120 {
			return fmt.Errorf("Provide a display name for parameter %s", p.Name)
		}
		if _, err := normalizeScheduleParameter(p, p.Default, false); err != nil {
			return err
		}
		known[p.Name] = true
	}
	for _, m := range scheduleParameterToken.FindAllStringSubmatch(v.Prompt, -1) {
		if !known[strings.TrimSpace(m[1])] {
			return fmt.Errorf("Prompt references an undefined parameter: %s", strings.TrimSpace(m[1]))
		}
	}
	return nil
}

func normalizeScheduleParameter(p ScheduleParameter, value string, enforceRequired bool) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) > 2000 {
		return "", fmt.Errorf("Parameter %s is too long", p.Name)
	}
	switch p.Type {
	case "string", "integer", "number", "boolean":
	default:
		return "", fmt.Errorf("Parameter %s has an invalid type", p.Name)
	}
	if value == "" {
		if enforceRequired && p.Required {
			return "", fmt.Errorf("Provide parameter: %s", p.Label)
		}
		return "", nil
	}
	valid := true
	switch p.Type {
	case "integer":
		_, err := strconv.ParseInt(value, 10, 64)
		valid = err == nil
	case "number":
		n, err := strconv.ParseFloat(value, 64)
		valid = err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	case "boolean":
		valid = value == "true" || value == "false"
	}
	if !valid {
		return "", fmt.Errorf("Parameter %s needs a valid %s value", p.Label, p.Type)
	}
	return value, nil
}

// Render resolves only this pinned version, in a single pass. Parameter values
// containing template syntax remain literal and cannot expand other parameters.
func (v SharedScheduleVersion) Render(input map[string]string) (string, map[string]string, error) {
	if err := v.Validate(); err != nil {
		return "", nil, err
	}
	values := map[string]string{}
	for _, p := range v.Parameters {
		value, ok := input[p.Name]
		if !ok {
			value = p.Default
		}
		normalized, err := normalizeScheduleParameter(p, value, true)
		if err != nil {
			return "", nil, err
		}
		values[p.Name] = normalized
	}
	for key := range input {
		if _, ok := values[key]; !ok {
			return "", nil, fmt.Errorf("Unknown parameter: %s", key)
		}
	}
	prompt := scheduleParameterToken.ReplaceAllStringFunc(v.Prompt, func(token string) string {
		return values[strings.TrimSpace(scheduleParameterToken.FindStringSubmatch(token)[1])]
	})
	return prompt, values, nil
}
