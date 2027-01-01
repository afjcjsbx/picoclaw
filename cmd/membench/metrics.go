package main

import (
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
)

// diaIDRe matches valid dia_id patterns like "D1:3", "D30:5".
var diaIDRe = regexp.MustCompile(`^D(\d+):(\d+)$`)

// SplitEvidenceIDs splits an evidence string that may contain multiple
// semicolon-separated or space-separated dia_ids. Only returns valid IDs.
// Example: "D8:6; D9:17" → ["D8:6", "D9:17"]
// Example: "D9:1 D4:4 D4:6" → ["D9:1", "D4:4", "D4:6"]
func SplitEvidenceIDs(evidence string) []string {
	if evidence == "" {
		return nil
	}
	// Split on semicolons first, then spaces
	parts := strings.Split(evidence, ";")
	var ids []string
	for _, part := range parts {
		for _, token := range strings.Fields(strings.TrimSpace(part)) {
			token = strings.TrimSpace(token)
			if diaIDRe.MatchString(token) {
				ids = append(ids, NormalizeDiaID(token))
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ids
}

// NormalizeDiaID strips leading zeros from the number parts of a dia_id.
// "D30:05" → "D30:5", "D10:003" → "D10:3"
func NormalizeDiaID(id string) string {
	m := diaIDRe.FindStringSubmatch(id)
	if m == nil {
		return id
	}
	session, _ := strconv.Atoi(m[1])
	turn, _ := strconv.Atoi(m[2])
	return fmt.Sprintf("D%d:%d", session, turn)
}

// TokenOverlapF1 computes token-level F1 between prediction and reference.
// Both strings are lowercased and split on whitespace.
func TokenOverlapF1(prediction, reference string) float64 {
	predTokens := tokenize(prediction)
	refTokens := tokenize(reference)

	if len(predTokens) == 0 && len(refTokens) == 0 {
		return 1.0
	}
	if len(predTokens) == 0 || len(refTokens) == 0 {
		return 0.0
	}

	refCount := map[string]int{}
	for _, t := range refTokens {
		refCount[t]++
	}
	predCount := map[string]int{}
	for _, t := range predTokens {
		predCount[t]++
	}

	var matches float64
	for token, pc := range predCount {
		if rc, ok := refCount[token]; ok {
			matches += float64(min(pc, rc))
		}
	}

	precision := matches / float64(len(predTokens))
	recall := matches / float64(len(refTokens))
	if precision+recall == 0 {
		return 0.0
	}
	return 2 * precision * recall / (precision + recall)
}

func tokenize(s string) []string {
	lower := strings.ToLower(s)
	return strings.Fields(lower)
}

// RecallHitRate computes the fraction of evidence dia_ids whose source turn
// text appears in the retrieved content (the assembled prompt for the answer
// call). It is a diagnostic for LoCoMo-only retrieval recall.
func RecallHitRate(evidenceIDs []string, conv *Conversation, retrievedContent string) float64 {
	if len(evidenceIDs) == 0 {
		return 1.0 // no evidence required
	}

	var expanded []string
	for _, id := range evidenceIDs {
		if split := SplitEvidenceIDs(id); split != nil {
			expanded = append(expanded, split...)
		}
	}
	if len(expanded) == 0 {
		log.Printf("WARNING: no valid dia_ids after expanding evidence %v", evidenceIDs)
		return 0
	}

	turnMap := make(map[string]string, len(conv.Turns))
	for i := range conv.Turns {
		if conv.Turns[i].DiaID != "" {
			turnMap[NormalizeDiaID(conv.Turns[i].DiaID)] = conv.Turns[i].Text
		}
	}

	lowerRetrieved := strings.ToLower(retrievedContent)
	found := 0
	resolvable := 0
	for _, diaID := range expanded {
		text, ok := turnMap[diaID]
		if !ok {
			log.Printf("WARNING: dia_id %q not found in conversation %s", diaID, conv.ID)
			continue
		}
		resolvable++
		if text != "" && strings.Contains(lowerRetrieved, strings.ToLower(text)) {
			found++
		}
	}
	if resolvable == 0 {
		return 0
	}
	return float64(found) / float64(resolvable)
}
