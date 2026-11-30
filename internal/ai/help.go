package ai

import (
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	helpdocs "github.com/sooquna/sooquna/web/marketing/src/content/docs"
)

// The help center (59) as the assistant's source for "how do I" questions.

type helpArticle struct {
	Slug, Locale, Title, Description string
	Paragraphs                       []string
	words                            map[string]int
}

var (
	helpOnce     sync.Once
	helpArticles []helpArticle
	reWord       = regexp.MustCompile(`[\p{L}\p{N}]+`)
	reFront      = regexp.MustCompile(`(?s)^---\n(.*?)\n---\n`)
	reMDXNoise   = regexp.MustCompile(`(?m)^\s*(\{/\*.*\*/\}|import .*|:::.*|<[A-Z][^>]*/?>|</[A-Z][^>]*>)\s*$`)
)

func loadHelp() []helpArticle {
	helpOnce.Do(func() {
		_ = fs.WalkDir(helpdocs.Files, ".", func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || path.Ext(p) != ".mdx" {
				return nil
			}
			raw, err := fs.ReadFile(helpdocs.Files, p)
			if err != nil {
				return err
			}
			a := helpArticle{Locale: "en"}
			rel := strings.TrimPrefix(p, "help/")
			if strings.HasPrefix(p, "ar/help/") {
				a.Locale, rel = "ar", strings.TrimPrefix(p, "ar/help/")
			}
			a.Slug = strings.TrimSuffix(rel, ".mdx")
			text := string(raw)
			if m := reFront.FindStringSubmatch(text); m != nil {
				for _, line := range strings.Split(m[1], "\n") {
					k, v, _ := strings.Cut(line, ":")
					v = strings.Trim(strings.TrimSpace(v), `"`)
					switch strings.TrimSpace(k) {
					case "title":
						a.Title = v
					case "description":
						a.Description = v
					}
				}
				text = text[len(m[0]):]
			}
			text = reMDXNoise.ReplaceAllString(text, "")
			for _, para := range strings.Split(text, "\n\n") {
				if para = strings.TrimSpace(para); para != "" {
					a.Paragraphs = append(a.Paragraphs, para)
				}
			}
			a.words = map[string]int{}
			for _, w := range reWord.FindAllString(strings.ToLower(a.Title+" "+a.Description+" "+text), -1) {
				a.words[w]++
			}
			helpArticles = append(helpArticles, a)
			return nil
		})
	})
	return helpArticles
}

type helpHit struct {
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Excerpt string `json:"excerpt"`
}

// searchHelp ranks articles in a language by the query's words (title and
// description count most) and returns the best passages.
func searchHelp(query, locale string, n int) []helpHit {
	terms := reWord.FindAllString(strings.ToLower(query), -1)
	type scored struct {
		a     *helpArticle
		score float64
	}
	var list []scored
	arts := loadHelp()
	for i := range arts {
		a := &arts[i]
		if a.Locale != locale {
			continue
		}
		head := strings.ToLower(a.Title + " " + a.Description)
		score := 0.0
		for _, t := range terms {
			if len([]rune(t)) < 3 {
				continue
			}
			if strings.Contains(head, t) {
				score += 5
			}
			if c := a.words[t]; c > 0 {
				score += 1 + float64(min(c, 10))/5
			}
		}
		if score > 0 {
			list = append(list, scored{a, score})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })
	var out []helpHit
	for _, s := range list {
		if len(out) == n {
			break
		}
		out = append(out, helpHit{Slug: s.a.Slug, Title: s.a.Title, Excerpt: bestPassage(s.a, terms, 2500)})
	}
	return out
}

// bestPassage is the article's description and the paragraphs that mention
// the query most, in their order, up to max characters.
func bestPassage(a *helpArticle, terms []string, limit int) string {
	type para struct{ i, hits int }
	ps := make([]para, 0, len(a.Paragraphs))
	for i, p := range a.Paragraphs {
		low := strings.ToLower(p)
		h := 0
		for _, t := range terms {
			if len([]rune(t)) >= 3 && strings.Contains(low, t) {
				h++
			}
		}
		ps = append(ps, para{i, h})
	}
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].hits > ps[j].hits })
	keep := map[int]bool{}
	size := len(a.Description)
	for _, p := range ps {
		if p.hits == 0 && len(keep) > 0 {
			break
		}
		if size+len(a.Paragraphs[p.i]) > limit {
			continue
		}
		keep[p.i] = true
		size += len(a.Paragraphs[p.i])
	}
	var b strings.Builder
	b.WriteString(a.Description)
	for i, p := range a.Paragraphs {
		if keep[i] {
			b.WriteString("\n\n" + p)
		}
	}
	return b.String()
}
