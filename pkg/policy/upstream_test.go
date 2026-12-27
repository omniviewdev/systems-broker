package policy_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// TestCatalogCitationsMatchUpstream compares every cited line with the pinned
// upstream file. It needs network access, so it runs only when
// POLICY_VERIFY_UPSTREAM=1; run it whenever the catalog changes.
func TestCatalogCitationsMatchUpstream(t *testing.T) {
	t.Parallel()
	if os.Getenv("POLICY_VERIFY_UPSTREAM") != "1" {
		t.Skip("set POLICY_VERIFY_UPSTREAM=1 to compare citations with upstream sources")
	}
	files := map[string][]string{}
	for _, entry := range policy.Catalog() {
		for _, citation := range entry.Proof {
			lines, cached := files[citation.RawURL()]
			if !cached {
				lines = fetchLines(t, citation.RawURL())
				files[citation.RawURL()] = lines
			}
			if citation.Line > len(lines) || strings.TrimLeft(lines[citation.Line-1], " \t") != citation.Text {
				t.Errorf("%s does not hold %q", citation.URL(), citation.Text)
			}
		}
	}
}

func fetchLines(t *testing.T, url string) []string {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("fetch %s: %v %d", url, err, response.StatusCode)
	}
	return strings.Split(string(body), "\n")
}
