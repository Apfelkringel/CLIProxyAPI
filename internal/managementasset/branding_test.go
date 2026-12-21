package managementasset

import (
	"strings"
	"testing"
)

func TestBrandShowsForkNameAndIcon(t *testing.T) {
	const oldIcon = "data:image/svg+xml,old"
	got := string(Brand([]byte(`<link rel="icon" type="image/svg+xml" href="` + oldIcon + `" />` +
		"<title>CLI Proxy API Management Center</title><script>x=`data:image/jpeg;base64,/9j+A==`;l.type=`image/jpeg`;w=`Welcome to CLI Proxy API.`;p=`data:image/png;base64,AA==`;" +
		"t={title:{abbr:`CPAMC`},splash:{title:`CLI Proxy API`},footer:{api_version:`CLI Proxy API Version`}}</script>")))

	for _, gone := range []string{oldIcon, "image/jpeg", "Management Center", "CPAMC", "Welcome to CLI", "title:`CLI Proxy API`"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q is still in the panel: %s", gone, got)
		}
	}
	for _, want := range []string{"<title>" + PanelName + "</title>", "api_version:`CLI Proxy API Version`", "x=`" + panelIcon + "`", `href="` + panelIcon + `"`, "p=`data:image/png;base64,AA==`"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in the panel: %s", want, got)
		}
	}
}

func TestBrandKeepsUnknownPanel(t *testing.T) {
	const other = "<html>other panel</html>"
	if got := string(Brand([]byte(other))); got != other {
		t.Fatalf("Brand() = %q, want it unchanged", got)
	}
}
