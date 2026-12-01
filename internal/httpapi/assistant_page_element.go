package httpapi

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"agentflow/internal/domain"
)

// Page elements the user picks in the native preview ride along as
// references of type "element". Unlike other references they are not looked
// up: the browser describes the element, so the description is bounded and
// framed as the user's context here.

const pageElementReference = "element"

var pageElementIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// pageElementStyleLimit bounds the computed styles kept per element.
const pageElementStyleLimit = 32

func pageElementContext(ref domain.AssistantReference) (domain.AssistantReference, string, error) {
	if !pageElementIDPattern.MatchString(ref.ID) || ref.Element == nil {
		return ref, "", fmt.Errorf("Invalid page element reference")
	}
	in := ref.Element
	e := &domain.AssistantPageElement{
		URL:       truncateRunes(strings.TrimSpace(in.URL), 2000),
		Title:     truncateRunes(in.Title, 200),
		Selector:  truncateRunes(in.Selector, 1000),
		Tag:       truncateRunes(in.Tag, 40),
		Text:      truncateRunes(in.Text, 500),
		HTML:      truncateRunes(in.HTML, 4000),
		Rect:      in.Rect,
		Viewport:  in.Viewport,
		Component: truncateRunes(in.Component, 200),
		Framework: truncateRunes(in.Framework, 40),
		Source:    truncateRunes(in.Source, 500),
	}
	if len(in.Styles) > 0 {
		keys := make([]string, 0, len(in.Styles))
		for k := range in.Styles {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		e.Styles = map[string]string{}
		for _, k := range keys {
			if len(e.Styles) == pageElementStyleLimit {
				break
			}
			e.Styles[truncateRunes(k, 60)] = truncateRunes(in.Styles[k], 200)
		}
	}
	name := strings.TrimSpace(truncateRunes(ref.Name, 80))
	if name == "" {
		name = e.Tag
	}
	canonical := domain.AssistantReference{Type: pageElementReference, ID: ref.ID, Name: name, Element: e}
	raw, _ := json.Marshal(e)
	text := "Page element the user selected in the conversation sidebar native preview \"" + name + "\", describing what to change this turn." +
		"When source/component is present, find code from it first; when verification is needed, open url with workbench_browser and inspect via selector. Element info: " + string(raw)
	return canonical, text, nil
}
