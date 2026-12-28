package service

import (
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
)

type KnowledgeSource struct{ ID, Name, Text string }
type KnowledgePassage struct {
	DocumentID string
	ChunkID    string
	Version    int
	Source     string
	Text       string
	Vector     []float64
}
type KnowledgeHit struct {
	DocumentID string  `json:"document_id"`
	ChunkID    string  `json:"chunk_id"`
	Version    int     `json:"version"`
	Source     string  `json:"source"`
	Text       string  `json:"text"`
	Score      float64 `json:"score"`
}

// Structural chunks are computed on the server without another model request.
// A heading accompanies every passage in its section, including table rows.
func SplitKnowledgeDocuments(documents []KnowledgeSource, revision int) []KnowledgePassage {
	result := []KnowledgePassage{}
	for _, doc := range documents {
		heading, current, ordinal := "", "", 0
		flush := func() {
			text := strings.TrimSpace(current)
			if text == "" {
				return
			}
			if heading != "" && !strings.HasPrefix(text, heading) {
				text = heading + "\n" + text
			}
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\n%d\n%s", doc.ID, ordinal, text))))
			result = append(result, KnowledgePassage{DocumentID: doc.ID, ChunkID: id, Version: revision, Source: doc.Name, Text: text})
			ordinal++
			current = ""
		}
		for _, line := range strings.Split(doc.Text, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") && strings.Contains(line, " ") {
				flush()
				heading = line
				if len([]rune(line)) <= 160 {
					continue
				}
				heading = string([]rune(line)[:160])
			}
			if line == "" {
				if len([]rune(current)) >= 400 {
					flush()
				}
				continue
			}
			units := []string{}
			start := 0
			for offset, r := range line {
				if strings.ContainsRune("。！？!?", r) {
					end := offset + len(string(r))
					units = append(units, line[start:end])
					start = end
				}
			}
			if start < len(line) {
				units = append(units, line[start:])
			}
			for _, unit := range units {
				runes := []rune(strings.TrimSpace(unit))
				for len(runes) > 0 {
					width := min(len(runes), 800)
					part := string(runes[:width])
					runes = runes[width:]
					if len([]rune(current))+len([]rune(part))+len([]rune(heading))+2 > 1000 {
						flush()
					}
					if current != "" {
						current += "\n"
					}
					current += part
				}
			}
		}
		flush()
		if ordinal == 0 && heading != "" {
			current = heading
			flush()
		}
	}
	return result
}

func NormalizeKnowledgeVector(vector []float64) ([]float64, error) {
	if len(vector) < 1 || len(vector) > 8192 {
		return nil, fmt.Errorf("invalid embedding dimension")
	}
	length := 0.
	for _, value := range vector {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("invalid embedding value")
		}
		length += value * value
	}
	if length <= 0 || math.IsInf(length, 0) {
		return nil, fmt.Errorf("empty embedding")
	}
	result := make([]float64, len(vector))
	length = math.Sqrt(length)
	for i, value := range vector {
		result[i] = value / length
	}
	return result, nil
}

func knowledgeTerms(text string) map[string]int {
	counts := map[string]int{}
	var ascii, han []rune
	flushASCII := func() {
		if len(ascii) > 0 {
			counts[string(ascii)]++
			ascii = nil
		}
	}
	flushHan := func() {
		if len(han) == 1 {
			counts[string(han)]++
		}
		for i := 0; i+1 < len(han); i++ {
			counts[string(han[i:i+2])]++
		}
		han = nil
	}
	for _, r := range strings.ToLower(text) {
		if unicode.Is(unicode.Han, r) {
			flushASCII()
			han = append(han, r)
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			flushHan()
			ascii = append(ascii, r)
		} else {
			flushASCII()
			flushHan()
		}
	}
	flushASCII()
	flushHan()
	return counts
}

func SearchKnowledge(passages []KnowledgePassage, query string, vector []float64, mode string, topK int) []KnowledgeHit {
	result := []KnowledgeHit{}
	if len(passages) == 0 || strings.TrimSpace(query) == "" {
		return result
	}
	terms := make([]map[string]int, len(passages))
	lengths := make([]float64, len(passages))
	df := map[string]int{}
	average := 0.
	for i, passage := range passages {
		terms[i] = knowledgeTerms(passage.Text)
		for term, count := range terms[i] {
			df[term]++
			lengths[i] += float64(count)
		}
		average += lengths[i]
	}
	average = max(average/float64(len(passages)), 1.)
	keyword, dense := make([]float64, len(passages)), make([]float64, len(passages))
	wanted := knowledgeTerms(query)
	for i, passage := range passages {
		if mode != "semantic" {
			for term := range wanted {
				tf := float64(terms[i][term])
				if tf == 0 {
					continue
				}
				idf := math.Log(1 + (float64(len(passages)-df[term])+.5)/(float64(df[term])+.5))
				keyword[i] += idf * tf * 2.2 / (tf + 1.2*(.25+.75*lengths[i]/average))
			}
		}
		if mode != "keyword" && len(vector) == len(passage.Vector) {
			score := 0.
			for j, v := range vector {
				score += v * passage.Vector[j]
			}
			if score >= .25 {
				dense[i] = score
			}
		}
	}
	rank := func(scores []float64) []int {
		order := []int{}
		for i, score := range scores {
			if score > 0 {
				order = append(order, i)
			}
		}
		slices.SortStableFunc(order, func(a, b int) int {
			if scores[a] > scores[b] {
				return -1
			}
			if scores[a] < scores[b] {
				return 1
			}
			return strings.Compare(passages[a].ChunkID, passages[b].ChunkID)
		})
		return order
	}
	scores := make([]float64, len(passages))
	if mode == "keyword" {
		copy(scores, keyword)
	} else if mode == "semantic" {
		copy(scores, dense)
	} else {
		for _, order := range [][]int{rank(keyword), rank(dense)} {
			for position, index := range order[:min(len(order), 50)] {
				scores[index] += 1 / float64(61+position)
			}
		}
	}
	order := rank(scores)
	for _, index := range order[:min(len(order), topK)] {
		p := passages[index]
		result = append(result, KnowledgeHit{p.DocumentID, p.ChunkID, p.Version, p.Source, p.Text, math.Round(scores[index]*1000000) / 1000000})
	}
	return result
}
