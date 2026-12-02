package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

// searchCheck is one line of a search-check file: a request and what its
// answer must look like.
type searchCheck struct {
	// Q is the request, as typed in the search box.
	Q string `json:"q"`
	// Top is how many results are looked at (default 20).
	Top int `json:"top"`
	// Want lists files (paths) that must be among the top results; Not
	// lists files that must not be.
	Want []string `json:"want"`
	Not  []string `json:"not"`
	// Every is a word that every top result must have in its caption or
	// tags, or in the name of the place it was taken in.
	Every string `json:"every"`
	// Min is the least number of results.
	Min int `json:"min"`
	// Place is part of the name of the place the request must be limited
	// to ("Kyoto"); NoPlace says it must not be limited to any ("orange").
	Place   string `json:"place"`
	NoPlace bool   `json:"noPlace"`
}

// runSearchCheck runs the requests in a file against the index and reports
// which of them still give the expected pictures. It is for trying a new
// model or a change to the ranking against your own library.
func runSearchCheck(ctx context.Context, svc *search.Service, cat *catalog.Catalog, file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var checks []searchCheck
	if err := json.Unmarshal(b, &checks); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	failed := 0
	for _, c := range checks {
		top := c.Top
		if top <= 0 {
			top = 20
		}
		res, err := svc.Search(ctx, c.Q, search.Options{})
		if err != nil {
			return fmt.Errorf("%q: %w", c.Q, err)
		}
		hits := res.Hits[:min(top, len(res.Hits))]
		shas := make([]string, len(hits))
		for i, h := range hits {
			shas[i] = h.SHA256
		}
		files, err := cat.LiveFilesBySHA256(ctx, shas)
		if err != nil {
			return err
		}
		place := map[string]int{} // path -> position among the top results, from 1
		for i, h := range hits {
			for _, f := range files[h.SHA256] {
				if _, ok := place[f.Path]; !ok {
					place[f.Path] = i + 1
				}
			}
		}
		var problems []string
		if len(res.Hits) < c.Min {
			problems = append(problems, fmt.Sprintf("%d results, want at least %d", len(res.Hits), c.Min))
		}
		for _, w := range c.Want {
			if place[w] == 0 {
				problems = append(problems, fmt.Sprintf("%s is not in the first %d", w, top))
			}
		}
		for _, n := range c.Not {
			if p := place[n]; p != 0 {
				problems = append(problems, fmt.Sprintf("%s is result %d", n, p))
			}
		}
		if word := strings.ToLower(c.Every); word != "" {
			for i, h := range hits {
				if !strings.Contains(strings.ToLower(h.Caption+" "+strings.Join(h.Tags, " ")+" "+h.Place), word) {
					problems = append(problems, fmt.Sprintf("result %d does not mention %q: %s", i+1, c.Every, h.Caption))
					break
				}
			}
		}
		read := ""
		if res.Plan.Area != nil {
			read = res.Plan.Area.Label
		}
		switch {
		case c.NoPlace && read != "":
			problems = append(problems, fmt.Sprintf("read as pictures taken in %s", read))
		case c.Place != "" && !strings.Contains(strings.ToLower(read), strings.ToLower(c.Place)):
			problems = append(problems, fmt.Sprintf("not read as pictures taken in %s (place: %q)", c.Place, read))
		}
		how := res.Mode
		if read != "" {
			how += ", in " + read
		}
		if res.Plan.Smart {
			how += ", read by the model"
		}
		if len(problems) == 0 {
			fmt.Printf("ok    %s (%d results, %s)\n", c.Q, len(res.Hits), how)
			continue
		}
		failed++
		fmt.Printf("FAIL  %s (%d results, %s)\n", c.Q, len(res.Hits), how)
		for _, p := range problems {
			fmt.Println("      " + p)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d searches did not give what was expected", failed, len(checks))
	}
	fmt.Printf("all %d searches gave what was expected\n", len(checks))
	return nil
}

// runPlaceCheck shows the vision model pictures whose place is known and
// reports how often the place it names is right. It is for judging the
// guesses it makes for pictures that do not say where they were taken.
func runPlaceCheck(ctx context.Context, ix *search.Indexer, n int) error {
	fmt.Printf("asking the model where %d pictures were taken that say so themselves...\n", n)
	r, err := ix.CheckGuesses(ctx, n)
	if err != nil {
		return err
	}
	for _, w := range r.Wrong {
		fmt.Println("wrong  " + w)
	}
	pct := func(a, b int) string {
		if b == 0 {
			return ""
		}
		return fmt.Sprintf(" (%d%%)", 100*a/b)
	}
	fmt.Printf("asked about %d pictures; the model named a place for %d, right for %d%s\n", r.Asked, r.Named, r.NamedRight, pct(r.NamedRight, r.Named))
	fmt.Printf("of those, %d are in parts of the world the library has other pictures from, and so would be used: right for %d%s\n", r.Placed, r.Right, pct(r.Right, r.Placed))
	return nil
}
