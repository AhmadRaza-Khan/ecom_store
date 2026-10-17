package art

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every kind is well-formed XML (librsvg rejects anything else).
func TestEveryKindIsValidSVG(t *testing.T) {
	for _, k := range Kinds() {
		for _, c := range []string{"#1c1917", "#f5f0e6", "#9f1239"} {
			d := xml.NewDecoder(bytes.NewReader(Render(Spec{Kind: k, Color: c})))
			for {
				_, err := d.Token()
				if errors.Is(err, io.EOF) {
					break
				}
				require.NoError(t, err, k)
			}
		}
	}
}
