package liquidsyntax

import (
	"fmt"
	"sync"

	"github.com/osteele/liquid"
	"github.com/osteele/liquid/render"
)

// Sooquna's own tags (the renderer's; TestSyntaxTagsMatch in internal/render
// keeps these lists equal to what it registers).
var (
	Tags   = []string{"content_for", "decrement", "increment", "layout", "render", "section", "sections"}
	Blocks = []string{"__capture", "form", "javascript", "paginate", "style", "stylesheet"}
)

var parser = sync.OnceValue(func() *liquid.Engine {
	e := liquid.NewEngine()
	e.UnregisterTag("include")
	e.UnregisterTag("render")
	none := func(render.Context) (string, error) { return "", nil }
	for _, t := range Tags {
		e.RegisterTag(t, none)
	}
	for _, b := range Blocks {
		e.RegisterBlock(b, none)
	}
	return e
})

// Check parses a theme file as the platform does (no rendering): the error
// is the syntax error, with its line.
func Check(path string, src []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("liquid syntax error in %s: %v", path, r)
		}
	}()
	_, err = parser().ParseTemplateLocation([]byte(Preprocess(string(src))), path, 1)
	return err
}
