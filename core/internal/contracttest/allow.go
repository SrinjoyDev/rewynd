package contracttest

import "strings"

// AllowedAdditions is the single list of additive changes the golden comparison permits. A key
// at a listed path is ignored when present on either side; any other new key fails the golden
// suite. Later cards extend this list, and only this list, naming the requirement that permits
// each entry.
//
// An entry is "<surface>:<path>":
//   - cli/<command>        the JSON that `rewynd <command> --json` prints; cli/stats-baseline is
//     `stats --baseline <name> --json` and cli/stats-snapshot the file `stats --save <name>` writes
//   - cli/flags            the command tree: "<command>" (a new command) or "<command>.<flag>"
//   - mcp/<tool>           the tool's structured output, and the same field in its output schema
//   - mcp/<tool>/input     a new input property; it must stay optional (absent from "required")
//
// A path joins object keys with "." and marks any array element with "[]", e.g.
// "request.queries[].params".
var AllowedAdditions = []string{
	// Dashboard Requirements REQ-060 criterion 1, Technical Design §6.4.

	// model.Query.params, wherever a full request is printed (REQ-040).
	"cli/show:queries[].params",
	"cli/watch:queries[].params",
	"cli/last-error:queries[].params",
	"mcp/get_request:request.queries[].params",
	"mcp/wait_for_request:request.queries[].params",
	"mcp/get_last_error:request.queries[].params",
	// list_requests prints summaries without queries, but its output schema declares the full
	// model.Request, so the same field appears there.
	"mcp/list_requests:requests[].queries[].params",
	// status.dashboard_url (REQ-003).
	"cli/status:dashboard_url",
	// dashboard_url on the MCP wrapper objects, never inside request (REQ-055).
	"mcp/get_request:dashboard_url",
	"mcp/wait_for_request:dashboard_url",
	"mcp/get_last_error:dashboard_url",
	"mcp/diagnose:dashboard_url",
	// An optional service on stats endpoints and endpoint deltas (REQ-034).
	"cli/stats:endpoints[].service",
	"cli/stats-baseline:endpoints[].service",
	"cli/stats-baseline:base.endpoints[].service",
	"cli/stats-baseline:cur.endpoints[].service",
	"cli/stats-snapshot:endpoints[].service",
	"mcp/get_load_stats:endpoints[].service",
	// Snapshot scope and saved time (REQ-036).
	"cli/stats-snapshot:scope",
	"cli/stats-snapshot:saved_at",
	// `rewynd serve --ui-addr`, `--no-ui` (REQ-001) and the new `rewynd ui` command (REQ-002).
	"cli/flags:serve.ui-addr",
	"cli/flags:serve.no-ui",
	"cli/flags:ui",

	// Agent Loop and Everyday Reliability Requirements §7, REQ-170 table.

	// --service on ls, watch, tail and last-error (REQ-110); on stats, by entry service (REQ-112).
	"cli/flags:ls.service",
	"cli/flags:watch.service",
	"cli/flags:tail.service",
	"cli/flags:last-error.service",
	"cli/flags:stats.service",
	// The scope field of a scoped `stats --json` (REQ-112).
	"cli/stats:scope",
	// watch --since and --lookback (REQ-102, REQ-103).
	"cli/flags:watch.since",
	"cli/flags:watch.lookback",
	// clear --json (REQ-102).
	"cli/flags:clear.json",
	// status --json cursor (REQ-102).
	"cli/status:cursor",
	// rewynd mcp --service (REQ-113).
	"cli/flags:mcp.service",
	// list_requests: input service; output cursor, scope (REQ-102, REQ-111).
	"mcp/list_requests/input:service",
	"mcp/list_requests:cursor",
	"mcp/list_requests:scope",
	// wait_for_request: inputs service, since, lookback_seconds, has_error, slow; output cursor,
	// scope (REQ-101 to REQ-107, REQ-111).
	"mcp/wait_for_request/input:service",
	"mcp/wait_for_request/input:since",
	"mcp/wait_for_request/input:lookback_seconds",
	"mcp/wait_for_request/input:has_error",
	"mcp/wait_for_request/input:slow",
	"mcp/wait_for_request:cursor",
	"mcp/wait_for_request:scope",
	// get_last_error: input service; output scope (REQ-111).
	"mcp/get_last_error/input:service",
	"mcp/get_last_error:scope",
	// get_stats: input service; output cursor, services, scope (REQ-102, REQ-111, REQ-114).
	"mcp/get_stats/input:service",
	"mcp/get_stats:cursor",
	"mcp/get_stats:services",
	"mcp/get_stats:scope",
	// get_load_stats: input service (entry service); scope field (REQ-112).
	"mcp/get_load_stats/input:service",
	"mcp/get_load_stats:scope",
	// clear: output cursor (REQ-102).
	"mcp/clear:cursor",
}

var allowed = func() map[string]bool {
	m := make(map[string]bool, len(AllowedAdditions))
	for _, a := range AllowedAdditions {
		m[a] = true
	}
	return m
}()

// Allowed reports whether a key may appear at path (in the "[]" form) of surface without
// failing the comparison. The MCP tools document (surface "mcp/tools") is checked against the
// entries of the tool each schema belongs to.
func Allowed(surface, path string) bool {
	if surface == ToolsSurface {
		return toolAllowed(path)
	}
	return allowed[surface+":"+path]
}

// ToolsSurface names the document of MCP tool names, stated inputs and schemas.
const ToolsSurface = "mcp/tools"

// toolAllowed maps a path in the tools document to the allowance of its tool:
//
//	<tool>.input_schema.properties.<p>, <tool>.stated_inputs.<p>  ->  mcp/<tool>/input:<p>
//	<tool>.output_schema.<schema path>                             ->  mcp/<tool>:<data path>
//
// A new tool, and a new entry in an input schema's "required", are never allowed: inputs may
// only gain optional properties (REQ-060 criterion 3, REQ-170 criterion 3).
func toolAllowed(path string) bool {
	seg := strings.Split(path, ".")
	if len(seg) < 3 {
		return false
	}
	tool := seg[0]
	switch {
	case len(seg) == 4 && seg[1] == "input_schema" && seg[2] == "properties",
		len(seg) == 3 && seg[1] == "stated_inputs":
		return allowed["mcp/"+tool+"/input:"+seg[len(seg)-1]]
	case seg[1] == "output_schema":
		data, ok := schemaToDataPath(seg[2:])
		return ok && allowed["mcp/"+tool+":"+data]
	}
	return false
}

// schemaToDataPath turns the path of a new key inside a JSON schema into the path of the data
// field it describes: "properties.request.properties.queries.items.properties.params" ->
// "request.queries[].params". A trailing "required.<p>" names field <p> of that object (a new
// field that is always present). Any other new schema keyword describes no new field.
func schemaToDataPath(seg []string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		switch seg[i] {
		case "properties", "required":
			if i+1 >= len(seg) || (seg[i] == "required" && i+2 != len(seg)) {
				return "", false
			}
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(seg[i+1])
			i++
		case "items":
			b.WriteString("[]")
		default:
			return "", false
		}
	}
	return b.String(), b.Len() > 0
}
