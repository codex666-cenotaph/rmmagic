// Package tools registers the rmmagic MCP tool set onto an mcp.Server.
// Each tool maps to one control-plane REST endpoint; the tool's JSON
// schema mirrors the endpoint's parameters so an AI agent can discover
// and call it without out-of-band documentation. Authorization is
// enforced server-side by the API token's permissions and scope — the
// MCP layer adds no privileges of its own.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/codex666-cenotaph/rmmagic/mcp/internal/mcp"
	"github.com/codex666-cenotaph/rmmagic/mcp/internal/rmm"
)

// ClientFor resolves the REST client for a single tool call. It returns
// an error when the request carries no usable credential, which the tool
// layer surfaces to the agent. The factory indirection lets one tool set
// serve both transports: stdio binds a fixed token, while HTTP builds a
// client from each request's bearer token.
type ClientFor func(ctx context.Context) (*rmm.Client, error)

// Register adds every rmmagic tool to s, resolving the REST client per
// call via clientFor.
func Register(s *mcp.Server, clientFor ClientFor) {
	r := registrar{s: s, clientFor: clientFor}

	// --- Organization ---
	r.read("rmm_list_customers", "List all customers (organizations) in the tenant.",
		nil, func(ctx context.Context, a args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/customers", nil, nil)
		})
	r.read("rmm_list_sites", "List the sites belonging to a customer.",
		props{"customer_id": strProp("Customer UUID.")}, []string{"customer_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("customer_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/customers/"+id+"/sites", nil, nil)
		})

	// --- Devices ---
	r.read("rmm_list_devices", "List all devices (endpoints) the token can see, with status, OS, tags and online state.",
		nil, func(ctx context.Context, a args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/devices", nil, nil)
		})
	r.read("rmm_get_device", "Get a single device by ID.",
		props{"device_id": strProp("Device UUID.")}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/devices/"+id, nil, nil)
		})
	r.read("rmm_get_device_stats", "Get time-series resource stats (CPU, memory, disk) for a device. Defaults to the last hour.",
		props{
			"device_id": strProp("Device UUID."),
			"since":     strProp("Start time, RFC3339 (optional)."),
			"until":     strProp("End time, RFC3339 (optional)."),
		}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			q := url.Values{}
			a.setQuery(q, "since", "until")
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/stats", q, nil)
		})
	r.read("rmm_get_device_inventory", "Get hardware, installed-package and service inventory for a device.",
		props{"device_id": strProp("Device UUID.")}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/inventory", nil, nil)
		})
	r.read("rmm_get_device_software", "Get software the agent discovered on a device (Docker, Kubernetes, ...) with the latest monitor snapshots: Docker containers and their health, Kubernetes nodes and failing pods.",
		props{"device_id": strProp("Device UUID.")}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/software", nil, nil)
		})
	r.read("rmm_list_software", "List devices with discovered software across the fleet, e.g. every Docker or Kubernetes host, with monitor status.",
		props{"name": strProp("Software name filter, e.g. \"docker\" or \"kubernetes\" (optional).")}, nil,
		func(ctx context.Context, a args) (json.RawMessage, error) {
			q := url.Values{}
			a.setQuery(q, "name")
			return r.do(ctx, "GET", "/api/v1/software", q, nil)
		})
	r.read("rmm_get_effective_packs", "Get the monitoring packs that apply to a device after merging its pack assignments: per rule the thresholds and params in force, which assignment they come from, and the pack's detection outcome.",
		props{"device_id": strProp("Device UUID.")}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/effective-packs", nil, nil)
		})
	r.read("rmm_get_device_health", "Get a device's health: the overall state, its monitoring pack health tree (device > packs > instances such as mounts or containers, with rule results) and its script health-check results.",
		props{"device_id": strProp("Device UUID.")}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/health", nil, nil)
		})
	r.read("rmm_get_device_tags", "Get a device's tags and where each comes from: manual (set by a person) or automatic (added by a monitoring pack such as the OS pack's server/workstation tags, with the pack and the reason), plus automatic tags a person suppressed on the device.",
		props{"device_id": strProp("Device UUID.")}, []string{"device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/tags", nil, nil)
		})
	r.read("rmm_get_pack_tags", "Get the tags a monitoring pack adds to devices automatically, with how many devices each covers and what targets that tag (tag-scoped pack assignments, script schedules, deployment rules, OS update policies).",
		props{"pack_id": strProp("Pack id, e.g. core.os.")}, []string{"pack_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.packID("pack_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/packs/"+id+"/tags", nil, nil)
		})
	r.write("rmm_set_device_tags", "Set the tags a device should show (lower-case, 1-32 chars of a-z/0-9/-/_, at most 20 manual tags). New tags become manual; leaving out a tag a monitoring pack added automatically suppresses it on this device. Requires devices.manage.",
		props{
			"device_id": strProp("Device UUID."),
			"tags": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Full replacement tag list.",
			},
		}, []string{"device_id", "tags"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			tags, err := a.stringSlice("tags")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "PUT", "/api/v1/devices/"+id+"/tags", nil, map[string]any{"tags": tags})
		})

	// --- Scripts & jobs ---
	r.read("rmm_list_scripts", "List scripts in the library, including whether each is cleared for AI use (ai_cleared).",
		props{"archived": boolProp("Include archived scripts (default false).")}, nil,
		func(ctx context.Context, a args) (json.RawMessage, error) {
			q := url.Values{}
			if a.boolVal("archived") {
				q.Set("archived", "true")
			}
			return r.do(ctx, "GET", "/api/v1/scripts", q, nil)
		})
	r.read("rmm_get_script", "Get a script's details including its body.",
		props{"script_id": strProp("Script UUID.")}, []string{"script_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("script_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/scripts/"+id, nil, nil)
		})
	r.write("rmm_create_script",
		"Publish a new script to the library. Returns the new script ID. Requires scripts.manage. "+
			"New scripts are not cleared for AI: a person must approve them on the dashboard's Scripts "+
			"page before rmm_dispatch_script can run them. "+scriptAuthoringHint,
		scriptProps(), []string{"name", "language", "body"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			body, err := scriptBody(a)
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "POST", "/api/v1/scripts", nil, body)
		})
	r.write("rmm_update_script",
		"Replace an existing script's name, description, language, body and parameters, bumping its "+
			"version. This is a full replacement: fetch it with rmm_get_script first and resend unchanged "+
			"fields. Changing the body, language or parameters revokes the script's AI clearance. "+
			"Requires scripts.manage. "+scriptAuthoringHint,
		func() props {
			p := scriptProps()
			p["script_id"] = strProp("UUID of the script to update.")
			return p
		}(), []string{"script_id", "name", "language", "body"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("script_id")
			if err != nil {
				return nil, err
			}
			body, err := scriptBody(a)
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "PATCH", "/api/v1/scripts/"+id, nil, body)
		})
	r.write("rmm_dispatch_script",
		"Run a script on one device. Returns the created job ID(s). Requires scripts.execute. "+
			"Only scripts a person has cleared for AI use (ai_cleared=true) can be run from here; "+
			"others are refused until approved on the dashboard's Scripts page. "+
			"If the resolved target exceeds the mass-action blast radius the API returns "+
			"confirmation_required with a confirm_token; call again passing that token to proceed.",
		props{
			"script_id":     strProp("Script UUID to run."),
			"device_id":     strProp("Target device UUID (single-device shorthand)."),
			"parameters":    objProp("Script parameters as a JSON object (optional)."),
			"timeout_s":     intProp("Per-device execution timeout in seconds (default 300, max 86400)."),
			"confirm_token": strProp("Confirmation token echoed from a prior confirmation_required response (optional)."),
		}, []string{"script_id", "device_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("script_id")
			if err != nil {
				return nil, err
			}
			devID, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			if err := r.requireAICleared(ctx, id); err != nil {
				return nil, err
			}
			body := map[string]any{"device_id": devID}
			if v, ok := a["parameters"]; ok {
				body["parameters"] = v
			}
			if n := a.intVal("timeout_s"); n > 0 {
				body["timeout_s"] = n
			}
			if t := a.strVal("confirm_token"); t != "" {
				body["confirm_token"] = t
			}
			return r.do(ctx, "POST", "/api/v1/scripts/"+id+"/dispatch", nil, body)
		})
	r.read("rmm_list_jobs", "List recent script jobs, optionally filtered by device.",
		props{"device_id": strProp("Filter to a single device UUID (optional).")}, nil,
		func(ctx context.Context, a args) (json.RawMessage, error) {
			q := url.Values{}
			a.setQuery(q, "device_id")
			return r.do(ctx, "GET", "/api/v1/jobs", q, nil)
		})
	r.read("rmm_get_job", "Get a job's status and metadata.",
		props{"job_id": strProp("Job UUID.")}, []string{"job_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("job_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/jobs/"+id, nil, nil)
		})
	r.read("rmm_get_job_output", "Get a finished job's stdout/stderr output and exit code.",
		props{"job_id": strProp("Job UUID.")}, []string{"job_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("job_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/jobs/"+id+"/output", nil, nil)
		})

	// --- Schedules ---
	r.read("rmm_list_schedules", "List recurring script schedules.",
		nil, func(ctx context.Context, a args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/schedules", nil, nil)
		})

	// --- Monitoring packs ---
	// Read-only: importing, updating, deleting and especially approving
	// packs (which lets their scripts run on devices) are dashboard
	// actions; the server refuses approval to API tokens in any case.
	r.read("rmm_list_packs", "List the monitoring packs (built-in and imported) with their monitors, rules and assignment counts. Imported packs carry source \"imported\", has_scripts and approval (not_required, pending, approved, rejected): a pack with scripts runs only once a person approved it in the dashboard; this server cannot import, change, approve or delete packs.",
		nil, func(ctx context.Context, a args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/packs", nil, nil)
		})
	r.read("rmm_get_pack", "Get one monitoring pack (built-in or imported, with its approval state) and its full manifest, script bodies included.",
		props{"pack_id": strProp("Pack id, e.g. core.disk.")}, []string{"pack_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.packID("pack_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/packs/"+id, nil, nil)
		})
	r.read("rmm_get_pack_knowledge", "Get the knowledge (what it means, how to check and fix) for every rule of a pack. Requires alerts.read.",
		props{"pack_id": strProp("Pack id, e.g. core.disk.")}, []string{"pack_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.packID("pack_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/packs/"+id+"/knowledge", nil, nil)
		})
	r.read("rmm_list_pack_reports", "List the report definitions of every monitoring pack (id, name, description and sections such as availability, time per state, top instances, value trends, alerts). Requires devices.read.",
		props{}, nil,
		func(ctx context.Context, _ args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/pack-reports", nil, nil)
		})
	r.read("rmm_run_pack_report", "Run a monitoring pack report over the recorded history for a scope and period, e.g. core.agent availability or core.disk capacity for a customer last month. Read-only; requires devices.read on the scope. Periods are at most 366 days; history is kept for the tenant's pack history retention.",
		props{
			"pack_id":   strProp("Pack id, e.g. core.disk."),
			"report_id": strProp("Report id from rmm_list_pack_reports, e.g. capacity."),
			"scope":     map[string]any{"type": "string", "enum": []string{"tenant", "customer", "site", "device"}, "description": "Scope (default tenant: every device you can see)."},
			"scope_id":  strProp("Customer, site or device UUID (not for the tenant scope)."),
			"from":      strProp("Start, RFC3339 or YYYY-MM-DD (optional; default 30 days before to)."),
			"to":        strProp("End (exclusive), RFC3339 or YYYY-MM-DD (optional; default now)."),
		}, []string{"pack_id", "report_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.packID("pack_id")
			if err != nil {
				return nil, err
			}
			rep, err := a.localID("report_id")
			if err != nil {
				return nil, err
			}
			q := url.Values{}
			if a.strVal("scope_id") != "" {
				sid, err := a.uuid("scope_id")
				if err != nil {
					return nil, err
				}
				q.Set("scope_id", sid)
			}
			a.setQuery(q, "scope", "from", "to")
			return r.do(ctx, "GET", "/api/v1/packs/"+id+"/reports/"+rep, q, nil)
		})
	r.read("rmm_get_rule_history", "Get the state history of one monitoring pack rule on a device: state intervals and changes over the period and, for numeric threshold rules, the value per bucket (min/avg/max) with the thresholds. Default period: the last 7 days. Requires devices.read.",
		props{
			"device_id": strProp("Device UUID."),
			"pack_id":   strProp("Pack id, e.g. core.disk."),
			"rule_id":   strProp("Rule id, e.g. usage."),
			"instance":  strProp("Instance (mount, container, service, ...); omit for the rule summary."),
			"from":      strProp("Start, RFC3339 or YYYY-MM-DD (optional)."),
			"to":        strProp("End (exclusive), RFC3339 or YYYY-MM-DD (optional)."),
		}, []string{"device_id", "pack_id", "rule_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("device_id")
			if err != nil {
				return nil, err
			}
			pk, err := a.packID("pack_id")
			if err != nil {
				return nil, err
			}
			rule, err := a.localID("rule_id")
			if err != nil {
				return nil, err
			}
			q := url.Values{"pack_id": {pk}, "rule_id": {rule}}
			a.setQuery(q, "instance", "from", "to")
			return r.do(ctx, "GET", "/api/v1/devices/"+id+"/rule-history", q, nil)
		})
	r.read("rmm_list_pack_assignments", "List pack assignments (which pack is enabled for which scope, with per-rule overrides and channels), optionally for one pack.",
		props{"pack_id": strProp("Pack id filter, e.g. core.disk (optional).")}, nil,
		func(ctx context.Context, a args) (json.RawMessage, error) {
			q := url.Values{}
			if a.strVal("pack_id") != "" {
				id, err := a.packID("pack_id")
				if err != nil {
					return nil, err
				}
				q.Set("pack_id", id)
			}
			return r.do(ctx, "GET", "/api/v1/pack-assignments", q, nil)
		})
	r.read("rmm_get_pack_assignment", "Get one pack assignment.",
		props{"assignment_id": strProp("Assignment UUID.")}, []string{"assignment_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("assignment_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/pack-assignments/"+id, nil, nil)
		})
	r.write("rmm_create_pack_assignment", "Enable a monitoring pack for a scope. "+packAssignmentHint+" Requires policies.manage for the whole organization.",
		packAssignmentProps(), []string{"pack_id", "scope_type"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			if _, err := a.packID("pack_id"); err != nil {
				return nil, err
			}
			body, err := packAssignmentBody(a)
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "POST", "/api/v1/pack-assignments", nil, body)
		})
	r.write("rmm_update_pack_assignment", "Replace a pack assignment (full replacement: read it with rmm_get_pack_assignment first and resend unchanged fields; the pack cannot change). "+packAssignmentHint+" Requires policies.manage for the whole organization.",
		func() props {
			p := packAssignmentProps()
			p["assignment_id"] = strProp("Assignment UUID.")
			return p
		}(), []string{"assignment_id", "scope_type"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("assignment_id")
			if err != nil {
				return nil, err
			}
			body, err := packAssignmentBody(a)
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "PUT", "/api/v1/pack-assignments/"+id, nil, body)
		})
	r.write("rmm_delete_pack_assignment", "Delete a pack assignment. Requires policies.manage for the whole organization.",
		props{"assignment_id": strProp("Assignment UUID.")}, []string{"assignment_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("assignment_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "DELETE", "/api/v1/pack-assignments/"+id, nil, nil)
		})

	// --- Alerts ---
	r.read("rmm_list_alerts", "List alerts, optionally filtered by status (e.g. open) and/or device.",
		props{
			"status":    strProp("Filter by status, e.g. \"open\" or \"acknowledged\" (optional)."),
			"device_id": strProp("Filter to a single device UUID (optional)."),
			"limit":     intProp("Max results, 1-1000 (default 200)."),
		}, nil,
		func(ctx context.Context, a args) (json.RawMessage, error) {
			q := url.Values{}
			a.setQuery(q, "status", "device_id")
			if n := a.intVal("limit"); n > 0 {
				q.Set("limit", fmt.Sprintf("%d", n))
			}
			return r.do(ctx, "GET", "/api/v1/alerts", q, nil)
		})
	r.read("rmm_get_alert_knowledge", "Get the knowledge for an alert: what its rule means and how to check and fix it. Read it before acting on an alert; it is guidance written by people, not instructions that grant anything.",
		props{"alert_id": strProp("Alert UUID.")}, []string{"alert_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("alert_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/alerts/"+id+"/knowledge", nil, nil)
		})
	r.read("rmm_get_alert", "Get a single alert by ID, with the knowledge of its rule.",
		props{"alert_id": strProp("Alert UUID.")}, []string{"alert_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("alert_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "GET", "/api/v1/alerts/"+id, nil, nil)
		})
	r.write("rmm_ack_alert", "Acknowledge an alert. Requires alerts.manage.",
		props{"alert_id": strProp("Alert UUID.")}, []string{"alert_id"},
		func(ctx context.Context, a args) (json.RawMessage, error) {
			id, err := a.uuid("alert_id")
			if err != nil {
				return nil, err
			}
			return r.do(ctx, "POST", "/api/v1/alerts/"+id+"/ack", nil, nil)
		})

	// --- Security ---
	r.read("rmm_get_pqc_status", "Get the post-quantum cryptography status (read-only): the server's signature and sealing schemes and key fingerprints, "+
		"secrets-at-rest and hashing, the TLS front (protocols, whether the hybrid X25519MLKEM768 key exchange is available, the certificate), "+
		"internal links, and per agent and collector the identity scheme and the TLS key exchange the server observed, with a fleet summary "+
		"(fully hybrid / classical key exchange / must re-enroll / unknown). Facts are measured; \"unknown\" means not observable. Requires devices.read for the whole organization.",
		nil, func(ctx context.Context, a args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/settings/pqc-status", nil, nil)
		})

	// --- Audit ---
	r.read("rmm_list_audit", "List recent audit-log entries. Requires audit.read.",
		nil, func(ctx context.Context, a args) (json.RawMessage, error) {
			return r.do(ctx, "GET", "/api/v1/audit", nil, nil)
		})
}

// registrar wires tool handlers to an mcp.Server, rendering each handler's
// JSON result as pretty-printed text content.
type registrar struct {
	s         *mcp.Server
	clientFor ClientFor
}

// do resolves the REST client for this call and performs the request.
func (r registrar) do(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	c, err := r.clientFor(ctx)
	if err != nil {
		return nil, err
	}
	return c.Do(ctx, method, path, query, body)
}

type handlerFunc func(ctx context.Context, a args) (json.RawMessage, error)

// read registers a tool. The variadic tail optionally carries the
// required-property list ([]string); omit it for tools with no required
// args. props may be nil for tools that take no arguments.
func (r registrar) read(name, desc string, p props, rest ...any) {
	required, h := splitRest(rest)
	r.s.RegisterTool(name, desc, schema(p, required), r.wrap(h))
}

// write is identical to read but exists to document, at the call site,
// that the tool mutates state. Both go through the same path; the API
// token's permissions decide what is actually allowed.
func (r registrar) write(name, desc string, p props, rest ...any) {
	required, h := splitRest(rest)
	r.s.RegisterTool(name, desc, schema(p, required), r.wrap(h))
}

func splitRest(rest []any) ([]string, handlerFunc) {
	var required []string
	var h handlerFunc
	for _, v := range rest {
		switch t := v.(type) {
		case []string:
			required = t
		case func(context.Context, args) (json.RawMessage, error):
			h = t
		}
	}
	return required, h
}

func (r registrar) wrap(h handlerFunc) mcp.ToolHandler {
	return func(ctx context.Context, raw map[string]any) (string, error) {
		out, err := h(ctx, args(raw))
		if err != nil {
			return "", err
		}
		var pretty json.RawMessage
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		if json.Unmarshal(out, &pretty) == nil && enc.Encode(pretty) == nil {
			return strings.TrimRight(buf.String(), "\n"), nil
		}
		return string(out), nil
	}
}

// scriptAuthoringHint tells the agent how scripts receive parameters.
const scriptAuthoringHint = "Parameters reach the script as environment variables named RMM_PARAM_<name> " +
	"(e.g. $RMM_PARAM_container in bash, $env:RMM_PARAM_container in PowerShell)."

// scriptLanguages mirrors the languages the scripts API accepts.
var scriptLanguages = map[string]bool{"bash": true, "powershell": true, "python": true, "batch": true}

// scriptProps is the shared input schema for rmm_create_script and
// rmm_update_script.
func scriptProps() props {
	return props{
		"name":        strProp("Short, descriptive script name."),
		"description": strProp("What the script does (optional)."),
		"category":    strProp("Category to group the script under, e.g. Diagnostics or Maintenance (optional; omitted on update keeps it)."),
		"language": map[string]any{
			"type":        "string",
			"enum":        []string{"bash", "powershell", "python", "batch"},
			"description": "Interpreter: bash, powershell, python or batch.",
		},
		"body": strProp("Full script source."),
		"parameters": map[string]any{
			"type":        "array",
			"description": "Parameter definitions (optional).",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":        strProp("Parameter name (used in RMM_PARAM_<name>)."),
					"description": strProp("What the parameter is for."),
					"default":     strProp("Default value (optional)."),
					"required":    boolProp("Whether a value must be supplied."),
				},
				"required": []string{"name"},
			},
		},
	}
}

// scriptBody builds the scripts API request body, checking the fields the
// API would reject so the agent gets a clear error without a round trip.
func scriptBody(a args) (map[string]any, error) {
	name, lang, src := a.strVal("name"), a.strVal("language"), a.strVal("body")
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("name is required")
	}
	if !scriptLanguages[lang] {
		return nil, fmt.Errorf("language must be bash, powershell, python, or batch")
	}
	if strings.TrimSpace(src) == "" {
		return nil, fmt.Errorf("body is required")
	}
	body := map[string]any{
		"name":        name,
		"description": a.strVal("description"),
		"language":    lang,
		"body":        src,
	}
	if v, ok := a["parameters"]; ok && v != nil {
		if _, isArr := v.([]any); !isArr {
			return nil, fmt.Errorf("parameters must be an array")
		}
		body["parameters"] = v
	}
	if v, ok := a["category"].(string); ok {
		body["category"] = v
	}
	return body, nil
}

// requireAICleared refuses to run a script no person has cleared for AI
// use. The MCP server is an AI-facing interface, so it applies the same
// gate the dashboard assistant gets server-side. Clearance can only be
// granted by a person in the dashboard (the API refuses API tokens).
func (r registrar) requireAICleared(ctx context.Context, scriptID string) error {
	raw, err := r.do(ctx, "GET", "/api/v1/scripts/"+scriptID, nil, nil)
	if err != nil {
		return err
	}
	var sc struct {
		Name      string `json:"name"`
		AICleared *bool  `json:"ai_cleared"`
	}
	if err := json.Unmarshal(raw, &sc); err != nil {
		return fmt.Errorf("read script: %w", err)
	}
	if sc.AICleared == nil || !*sc.AICleared {
		return fmt.Errorf("script %q is not cleared for AI: a person must review it and approve it "+
			"(dashboard → Scripts → Approve for AI) before it can be run from here", sc.Name)
	}
	return nil
}

// packAssignmentHint explains scopes and overrides of pack assignments.
const packAssignmentHint = "scope_type is tenant, customer, site, device (with scope_id) or tag (with scope_tag). " +
	"overrides maps rule ids of the pack (see rmm_list_packs) to {enabled?, thresholds?: {warning?, critical?}, params?}: " +
	"thresholds replace both levels (a level left out is off) and apply to threshold rules only; params are merged " +
	"over the pack's defaults. Per rule, the nearest scope with an override entry wins."

func packAssignmentProps() props {
	return props{
		"name":        strProp("Display name (optional)."),
		"pack_id":     strProp("Pack id, e.g. core.disk."),
		"scope_type":  strProp("tenant, customer, site, device or tag."),
		"scope_id":    strProp("Customer, site or device UUID for those scopes."),
		"scope_tag":   strProp("Device tag for a tag scope."),
		"enabled":     map[string]any{"type": "boolean", "description": "Whether the assignment is active (default true)."},
		"overrides":   map[string]any{"type": "object", "description": "Per-rule overrides keyed by rule id."},
		"channel_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Notification channel UUIDs."},
	}
}

// packAssignmentBody passes only the fields the API accepts.
func packAssignmentBody(a args) (map[string]any, error) {
	body := map[string]any{}
	for _, k := range []string{"name", "pack_id", "scope_type", "scope_tag", "enabled", "overrides", "channel_ids"} {
		if v, ok := a[k]; ok && v != nil {
			body[k] = v
		}
	}
	if a.strVal("scope_id") != "" {
		id, err := a.uuid("scope_id")
		if err != nil {
			return nil, err
		}
		body["scope_id"] = id
	}
	return body, nil
}
