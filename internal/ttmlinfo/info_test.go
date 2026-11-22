package ttmlinfo

import "testing"

const sample = `<?xml version="1.0"?><tt xmlns="http://www.w3.org/ns/ttml" xmlns:ttm="http://www.w3.org/ns/ttml#metadata" xmlns:sing="x"><head><metadata>
<ttm:agent type="person" xml:id="v1"><ttm:name type="full">Léa</ttm:name></ttm:agent><ttm:agent type="person" xml:id="v2"/>
<sing:provenance source="ai" model="m/2" needsReview="false"/></metadata></head><body><div>
<p begin="1" end="2" ttm:agent="v1" sing:confidence="0.80"><span begin="1" end="1.3">Hel</span><span begin="1.3" end="1.6">lo</span></p>
<p begin="3" end="4" ttm:agent="v2" sing:confidence="0.60"><span begin="3" end="4">you</span></p></div></body></tt>`

func TestRead(t *testing.T) {
	i := Read([]byte(sample))
	if i.Timing != "syllable" || !i.IsDuet || i.Source != "ai" || i.Model != "m/2" {
		t.Fatalf("unexpected %+v", i)
	}
	if len(i.Agents) != 2 || i.Agents[0].Name != "Léa" {
		t.Fatalf("agents %+v", i.Agents)
	}
	if i.Confidence < 0.69 || i.Confidence > 0.71 {
		t.Fatalf("confidence %v", i.Confidence)
	}
}

func TestRank(t *testing.T) {
	if Rank("human", "line", 0) <= Rank("ai", "syllable", 1) {
		t.Fatal("human must beat ai")
	}
	if Rank("ai", "syllable", 0.5) <= Rank("ai", "word", 0.9) {
		t.Fatal("syllable must beat word")
	}
}
