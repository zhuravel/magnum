package jira

import (
	"strings"
	"testing"
)

// With an API URL (config.Jira's api_url) every call goes there, and the
// issue's link still names the site (URL).
func TestCallsGoToTheAPIURLAndLinksKeepTheSite(t *testing.T) {
	c, fake := answering(t, "200", issueJSON)
	c.APIURL = "https://api.example.com/ex/jira/cloud-1/"
	tk, err := c.Ticket(t.Context(), "PS-123")
	if err != nil {
		t.Fatal(err)
	}
	if tk.URL != testSite+"/browse/PS-123" {
		t.Errorf("link %q, want the site's", tk.URL)
	}
	if err := c.Myself(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := fake.CallsWithPrefix("curl")
	if len(calls) < 2 {
		t.Fatalf("curl calls = %d", len(calls))
	}
	for _, call := range calls {
		conf := string(call.Stdin)
		if !strings.Contains(conf, `url = "https://api.example.com/ex/jira/cloud-1/rest/api/2/`) || strings.Contains(conf, "atlassian.net") {
			t.Errorf("a call went elsewhere than the API URL:\n%s", conf)
		}
	}
	searchC, searchFake := answering(t, "200", searchJSON)
	searchC.APIURL = "https://api.example.com/ex/jira/cloud-1"
	got, err := searchC.Search(t.Context(), "weekly digest numbers", 5)
	if err != nil || len(got) == 0 || got[0].URL != testSite+"/browse/"+got[0].Key {
		t.Fatalf("Search = %+v, %v: want the site's links", got, err)
	}
	if conf := string(searchFake.CallsWithPrefix("curl")[0].Stdin); !strings.Contains(conf, `url = "https://api.example.com/ex/jira/cloud-1/rest/api/3/search/jql`) {
		t.Errorf("the search went elsewhere:\n%s", conf)
	}
}
