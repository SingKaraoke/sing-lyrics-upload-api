// Package ttmlinfo reads the metadata upload-api stores next to a TTML file:
// timing level, singer agents, translations and the uploader's provenance tag.
package ttmlinfo

import (
	"encoding/xml"
	"strconv"
	"strings"
)

type Agent struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Type string `json:"type"`
}

type Info struct {
	Timing         string  // line | word | syllable
	Agents         []Agent
	IsDuet         bool
	HasTranslation bool
	HasRoman       bool
	Source         string  // from <sing:provenance source=…>, if present
	Model          string
	NeedsReview    bool
	Confidence     float64 // mean of sing:confidence on <p>, 0 when absent
}

// Read never fails on unknown content: anything it cannot understand is left at its zero value.
func Read(data []byte) Info {
	info := Info{Timing: "line"}
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	var pDepth, spansInP int
	var lastSpanEnd string
	var confSum float64
	var confN int
	agentsUsed := map[string]bool{}
	syllables := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			attr := func(local string) string {
				for _, a := range t.Attr {
					if a.Name.Local == local {
						return a.Value
					}
				}
				return ""
			}
			switch t.Name.Local {
			case "agent":
				if pDepth == 0 {
					info.Agents = append(info.Agents, Agent{ID: attr("id"), Type: orDefault(attr("type"), "person")})
				}
			case "name":
				if len(info.Agents) > 0 && pDepth == 0 {
					var n string
					if dec.DecodeElement(&n, &t) == nil {
						info.Agents[len(info.Agents)-1].Name = strings.TrimSpace(n)
					}
				}
			case "translation":
				info.HasTranslation = true
			case "transliteration":
				info.HasRoman = true
			case "provenance":
				info.Source = attr("source")
				info.Model = attr("model")
				info.NeedsReview = attr("needsReview") == "true"
			case "p":
				pDepth++
				spansInP = 0
				if a := attr("agent"); a != "" {
					agentsUsed[a] = true
				}
				if c, err := strconv.ParseFloat(attr("confidence"), 64); err == nil {
					confSum += c
					confN++
				}
			case "span":
				if pDepth > 0 && attr("begin") != "" {
					spansInP++
					if info.Timing == "line" {
						info.Timing = "word"
					}
					lastSpanEnd = attr("end")
				}
			}
		case xml.CharData:
			_ = lastSpanEnd
		case xml.EndElement:
			if t.Name.Local == "p" && pDepth > 0 {
				pDepth--
			}
		}
	}
	// Syllables: adjacent spans with no space between them inside a word.
	if info.Timing == "word" && strings.Contains(string(data), "</span><span") {
		syllables = true
	}
	if syllables {
		info.Timing = "syllable"
	}
	people := 0
	for id := range agentsUsed {
		isGroup := false
		for _, a := range info.Agents {
			if a.ID == id && a.Type == "group" {
				isGroup = true
			}
		}
		if !isGroup {
			people++
		}
	}
	info.IsDuet = people >= 2
	if confN > 0 {
		info.Confidence = confSum / float64(confN)
	}
	return info
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Rank orders versions on read: human over provider over AI, then syllable over
// word over line, then higher confidence (API-04).
func Rank(source, timing string, confidence float64) float64 {
	s := map[string]float64{"human": 3, "provider": 2, "ai": 1}[source]
	t := map[string]float64{"syllable": 3, "word": 2, "line": 1}[timing]
	return s*100 + t*10 + confidence
}
