package memory

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// stopwords are dropped by Tokenize so keyword scores reflect content words.
var stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true,
	"but": true, "by": true, "do": true, "does": true, "for": true, "from": true, "has": true,
	"have": true, "he": true, "her": true, "his": true, "i": true, "in": true, "is": true,
	"it": true, "its": true, "me": true, "my": true, "of": true, "on": true, "or": true,
	"our": true, "she": true, "so": true, "that": true, "the": true, "their": true,
	"them": true, "they": true, "this": true, "to": true, "was": true, "we": true,
	"were": true, "what": true, "which": true, "who": true, "will": true, "with": true,
	"you": true, "your": true, "user": true, "users": true,
}

// Tokenize lowercases text, splits it on anything that is not a letter or
// digit, drops stopwords and applies a light plural/possessive stemmer.
func Tokenize(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.Trim(f, "'")
		f = strings.TrimSuffix(f, "'s")
		if f == "" || stopwords[f] {
			continue
		}
		out = append(out, stem(f))
	}
	return out
}

func stem(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us"):
		return w[:len(w)-1]
	}
	return w
}

// Cosine returns the cosine similarity of a and b (0 if lengths differ or a
// vector is zero).
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// BM25 scores documents against a query with Okapi BM25 (k1=1.2, b=0.75).
// The corpus statistics come from the documents given, which is what a
// filtered brute-force store has at hand.
func BM25(query string, docs []string) []float64 {
	q := Tokenize(query)
	scores := make([]float64, len(docs))
	if len(q) == 0 || len(docs) == 0 {
		return scores
	}
	const k1, b = 1.2, 0.75
	tf := make([]map[string]int, len(docs))
	lens := make([]float64, len(docs))
	df := map[string]int{}
	var total float64
	for i, d := range docs {
		toks := Tokenize(d)
		m := make(map[string]int, len(toks))
		for _, t := range toks {
			m[t]++
		}
		for t := range m {
			df[t]++
		}
		tf[i] = m
		lens[i] = float64(len(toks))
		total += lens[i]
	}
	avg := total / float64(len(docs))
	if avg == 0 {
		avg = 1
	}
	n := float64(len(docs))
	seen := map[string]bool{}
	for _, term := range q {
		if seen[term] {
			continue
		}
		seen[term] = true
		if df[term] == 0 {
			continue
		}
		idf := math.Log(1 + (n-float64(df[term])+0.5)/(float64(df[term])+0.5))
		for i := range docs {
			f := float64(tf[i][term])
			if f == 0 {
				continue
			}
			scores[i] += idf * f * (k1 + 1) / (f + k1*(1-b+b*lens[i]/avg))
		}
	}
	return scores
}

// TopK sorts scored items by descending score (ties by ID) and keeps k.
func TopK(s []Scored, k int) []Scored {
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].Score != s[j].Score {
			return s[i].Score > s[j].Score
		}
		return s[i].Item.ID < s[j].Item.ID
	})
	if k > 0 && len(s) > k {
		s = s[:k]
	}
	return s
}
