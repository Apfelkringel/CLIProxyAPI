package managementasset

import (
	"bytes"
	"regexp"
)

// PanelName is the name this fork shows in the control panel.
const PanelName = "Apfelkringel Proxy"

// panelIcon is an apple ring, percent-encoded so that it fits HTML attributes and JS strings.
const panelIcon = "data:image/svg+xml,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%20viewBox%3D%220%200%2032%2032%22%3E" +
	"%3Ccircle%20cx%3D%2216%22%20cy%3D%2218%22%20r%3D%229%22%20fill%3D%22none%22%20stroke%3D%22%23c62828%22%20stroke-width%3D%229%22%2F%3E" +
	"%3Ccircle%20cx%3D%2216%22%20cy%3D%2218%22%20r%3D%228.5%22%20fill%3D%22none%22%20stroke%3D%22%23ffe9b8%22%20stroke-width%3D%225.5%22%2F%3E" +
	"%3Cpath%20d%3D%22M16%205c0-3%203-5%207-4%200%203-3%205-7%204z%22%20fill%3D%22%2343a047%22%2F%3E%3C%2Fsvg%3E"

var (
	iconHref = regexp.MustCompile(`<link rel="icon"[^>]*?href="(data:[^"]+)"`)
	// The panel embeds no JPEG besides its logo.
	logoJPEG = regexp.MustCompile(`data:image/jpeg;base64,[A-Za-z0-9+/=]+`)
)

// Brand puts this fork's name and icon into the downloaded control panel. The file on
// disk stays as released, so its digest check and updates keep working. Texts a later
// panel release words differently simply stay as they are.
func Brand(html []byte) []byte {
	if icon := iconHref.FindSubmatch(html); icon != nil {
		html = bytes.ReplaceAll(html, icon[1], []byte(panelIcon))
	}
	html = logoJPEG.ReplaceAllLiteral(html, []byte(panelIcon))
	for _, text := range [][2]string{
		{"CLI Proxy API Management Center", PanelName},
		{".type=`image/jpeg`", ".type=`image/svg+xml`"},
		{"Welcome to CLI Proxy API", "Welcome to " + PanelName},
		{"abbr:`CPAMC`", "abbr:`" + PanelName + "`"},
		{"splash:{title:`CLI Proxy API`", "splash:{title:`" + PanelName + "`"},
	} {
		html = bytes.ReplaceAll(html, []byte(text[0]), []byte(text[1]))
	}
	return html
}
