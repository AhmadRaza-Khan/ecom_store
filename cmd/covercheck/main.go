// Command covercheck is the CI coverage gate (specs 37 §2): coverage must
// not drop. It reads a cross-package profile (go test
// -coverpkg=./internal/... -coverprofile=coverage.out ./...) and fails when
// a package in the floors file is below its floor. Floors only go up: raise
// one when a package gains tests (-update writes the current values,
// rounded down, for the packages already listed).
//
//	go run ./cmd/covercheck -profile coverage.out -floors .github/coverage-floors.txt
package main

import (
	"bufio"
	"flag"
	"fmt"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

const module = "github.com/sooquna/sooquna/"

func main() {
	profile := flag.String("profile", "coverage.out", "coverage profile")
	floors := flag.String("floors", ".github/coverage-floors.txt", "package floors (\"package percent\" per line)")
	const slack = 0.5
	update := flag.Bool("update", false, "raise the floors to the current coverage")
	flag.Parse()

	cov, err := packageCoverage(*profile)
	if err != nil {
		fail(err)
	}
	lines, err := os.ReadFile(*floors)
	if err != nil {
		fail(err)
	}
	var out []string
	failed := false
	for _, line := range strings.Split(string(lines), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.HasPrefix(line, "#") {
			out = append(out, line)
			continue
		}
		pkg, floor := f[0], mustFloat(f[1])
		got, ok := cov[pkg]
		if !ok {
			fmt.Printf("FAIL %-32s no coverage data (renamed? update %s)\n", pkg, *floors)
			failed = true
			out = append(out, line)
			continue
		}
		switch {
		case *update && math.Floor(got-slack) > floor:
			// Half a point below the measurement: property tests draw new
			// inputs each run, so coverage moves by a few tenths.
			fmt.Printf("     %-32s %5.1f%% (floor %5.1f%% -> %5.1f%%)\n", pkg, got, floor, math.Floor(got-slack))
			out = append(out, fmt.Sprintf("%s %.0f", pkg, math.Floor(got-slack)))
			continue
		case got+0.05 < floor:
			fmt.Printf("FAIL %-32s %5.1f%%, below its floor of %.1f%%\n", pkg, got, floor)
			failed = true
		default:
			fmt.Printf("ok   %-32s %5.1f%% (floor %.1f%%)\n", pkg, got, floor)
		}
		out = append(out, line)
	}
	if *update {
		if err := os.WriteFile(*floors, []byte(strings.Join(out, "\n")), 0o644); err != nil { //nolint:gosec // a committed text file
			fail(err)
		}
		return
	}
	if failed {
		fmt.Println("\nCoverage went down. Add tests, or if code moved, update the floors in", *floors)
		os.Exit(1)
	}
}

// packageCoverage: statements covered per package (a block counts once,
// however many test binaries ran it).
func packageCoverage(file string) (map[string]float64, error) {
	f, err := os.Open(file) //nolint:gosec // CI input
	if err != nil {
		return nil, err
	}
	defer f.Close()
	type block struct {
		stmts   int
		covered bool
	}
	blocks := map[string]block{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "mode:") || line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		stmts, _ := strconv.Atoi(f[1])
		count, _ := strconv.Atoi(f[2])
		b := blocks[f[0]]
		b.stmts = stmts
		b.covered = b.covered || count > 0
		blocks[f[0]] = b
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	total, covered := map[string]int{}, map[string]int{}
	for loc, b := range blocks {
		file := loc[:strings.LastIndexByte(loc, ':')]
		// gqlgen's generated executor and models (specs-v2/56) aren't
		// hand-written code: they'd outweigh it without saying anything.
		if base := path.Base(file); base == "generated.go" || base == "models_gen.go" {
			continue
		}
		pkg := strings.TrimPrefix(path.Dir(file), module)
		total[pkg] += b.stmts
		if b.covered {
			covered[pkg] += b.stmts
		}
		if strings.HasPrefix(pkg, "internal/") {
			total["internal"] += b.stmts
			if b.covered {
				covered["internal"] += b.stmts
			}
		}
	}
	out := map[string]float64{}
	keys := make([]string, 0, len(total))
	for k := range total {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if total[k] > 0 {
			out[k] = 100 * float64(covered[k]) / float64(total[k])
		}
	}
	return out, nil
}

func mustFloat(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
	if err != nil {
		fail(fmt.Errorf("bad floor %q", s))
	}
	return v
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "covercheck:", err)
	os.Exit(2)
}
