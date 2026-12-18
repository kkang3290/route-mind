package controlplane

import (
	"encoding/json"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
)

// AdminContract derives DTO shapes from the server's JSON types. Regeneration
// is checked in CI; inference protocols deliberately do not use these envelopes.
func AdminContract() map[string]any {
	schemas := map[string]any{}
	var shape func(reflect.Type) map[string]any
	shape = func(t reflect.Type) map[string]any {
		if t == reflect.TypeFor[json.RawMessage]() {
			return map[string]any{}
		}
		if t == reflect.TypeFor[time.Time]() {
			return map[string]any{"type": "string", "format": "date-time"}
		}
		if t.Kind() == reflect.Pointer {
			return map[string]any{"anyOf": []any{shape(t.Elem()), map[string]any{"type": "null"}}}
		}
		switch t.Kind() {
		case reflect.Struct:
			name := t.Name()
			if name == "Limits" && strings.HasSuffix(t.PkgPath(), "/pkg/agent") {
				name = "AgentLimits"
			}
			if _, ok := schemas[name]; ok {
				return map[string]any{"$ref": "#/components/schemas/" + name}
			}
			schemas[name] = map[string]any{}
			props := map[string]any{}
			required := []string{}
			var fields func(reflect.Type)
			fields = func(s reflect.Type) {
				for i := 0; i < s.NumField(); i++ {
					f := s.Field(i)
					if !f.IsExported() {
						continue
					}
					tag := f.Tag.Get("json")
					if tag == "-" {
						continue
					}
					if f.Anonymous && tag == "" {
						fields(f.Type)
						continue
					}
					bits := strings.Split(tag, ",")
					key := bits[0]
					if key == "" {
						key = f.Name
					}
					v := shape(f.Type)
					if f.Tag.Get("schema") == "nullable" {
						v = map[string]any{"anyOf": []any{v, map[string]any{"type": "null"}}}
					}
					if strings.Contains(tag, ",string") {
						v = map[string]any{"type": "string", "pattern": "^-?[0-9]+$"}
					}
					props[key] = v
					if !strings.Contains(tag, ",omitempty") {
						required = append(required, key)
					}
				}
			}
			fields(t)
			schemas[name] = map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
			return map[string]any{"$ref": "#/components/schemas/" + name}
		case reflect.Slice, reflect.Array:
			return map[string]any{"type": "array", "items": shape(t.Elem())}
		case reflect.Map:
			return map[string]any{"type": "object", "additionalProperties": shape(t.Elem())}
		case reflect.Bool:
			return map[string]any{"type": "boolean"}
		case reflect.String:
			return map[string]any{"type": "string"}
		case reflect.Int, reflect.Int64, reflect.Int32, reflect.Uint, reflect.Uint64:
			return map[string]any{"type": "integer", "format": "int64"}
		case reflect.Float32, reflect.Float64:
			return map[string]any{"type": "number"}
		default:
			return map[string]any{}
		}
	}
	for _, v := range []any{Analysis{}, Export{}, Report{}, Invitation{}, InviteResult{}, Role{}, Group{}, ProjectView{}, WorkspaceAction{}, Member{}, LoginInput{}, PersonalKey{}, Entity{}, EntityInput{}, KeyInfo{}, KeyInput{}, KeyCreated{}, Document{}, Revision{}, State{}, UsageReport{}, RequestRecord{}, AttemptRecord{}, Session{}, PolicyRecord{}, ModelDraftInput{}, DeploymentDraftInput{}, PriceDraftInput{}, DeploymentView{}, PriceView{}, Policy{}, Instance{}, AuditEvent{}, Connection{}, QuotaResource{}, LedgerEvent{}} {
		shape(reflect.TypeOf(v))
	}
	ref := func(name string) map[string]any { return map[string]any{"$ref": "#/components/schemas/" + name} }
	envelope := func(v any) map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{"data": v}, "required": []string{"data"}}
	}
	page := func(name string) map[string]any {
		v := envelope(map[string]any{"type": "array", "items": ref(name)})
		v["properties"].(map[string]any)["next_cursor"] = map[string]any{"type": "string"}
		return v
	}
	paths := map[string]any{}
	add := func(path, method, status string, response any, body any) {
		item, _ := paths[path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[path] = item
		}
		parameters := []any{}
		for _, key := range regexp.MustCompile(`\{([^}]+)\}`).FindAllStringSubmatch(path, -1) {
			parameters = append(parameters, map[string]any{"name": key[1], "in": "path", "required": true, "schema": map[string]any{"type": "string"}})
		}
		if method == "get" {
			type qparam struct {
				name     string
				required bool
			}
			var qparams []qparam
			switch path {
			case "/analytics", "/me/usage":
				qparams = []qparam{
					{"project_id", true}, {"group_id", false}, {"user_id", false}, {"model", false},
					{"provider", false}, {"deployment", false}, {"days", true}, {"dimension", true},
				}
			case "/reports":
				qparams = []qparam{{"id", true}}
			case "/me/quota":
				qparams = []qparam{{"group_id", true}}
			case "/users":
				qparams = []qparam{{"project_id", false}, {"group_id", false}, {"cursor", false}, {"search", false}}
			case "/me/projects":
				qparams = []qparam{{"cursor", false}}
			case "/groups", "/roles", "/me/keys", "/me/audit":
				qparams = []qparam{{"project_id", true}, {"cursor", false}}
			case "/tenants", "/projects", "/principals", "/keys", "/config-revisions":
				qparams = []qparam{{"cursor", false}, {"limit", false}, {"project_id", false}}
			case "/requests", "/attempts", "/requests/{id}/attempts":
				qparams = []qparam{{"cursor", false}, {"limit", false}, {"project_id", false}, {"model", false}, {"state", false}, {"request_id", false}, {"from", false}, {"to", false}}
			case "/attempts/{id}/events":
				qparams = []qparam{{"cursor", false}, {"limit", false}}
			case "/audit-events":
				qparams = []qparam{{"cursor", false}, {"limit", false}, {"project_id", false}, {"from", false}, {"to", false}}
			case "/usage":
				qparams = []qparam{{"project_id", false}, {"model", false}, {"from", false}, {"to", false}}
			}
			for _, qp := range qparams {
				p := map[string]any{"name": qp.name, "in": "query", "schema": map[string]any{"type": "string"}}
				if qp.required {
					p["required"] = true
				}
				parameters = append(parameters, p)
			}
		} else if path != "/auth/login" && path != "/auth/activate" {
			parameters = append(parameters, map[string]any{"name": "X-CSRF-Token", "in": "header", "required": true, "schema": map[string]any{"type": "string"}})
		}
		responses := map[string]any{status: map[string]any{"description": "Success", "content": map[string]any{"application/json": map[string]any{"schema": response}}}, "default": map[string]any{"description": "Error: non-success HTTP status with error.code and error.message", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object", "properties": map[string]any{"error": map[string]any{"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string"}, "message": map[string]any{"type": "string"}}}}}}}}}
		if status == "204" {
			responses[status] = map[string]any{"description": "No content"}
		}
		op := map[string]any{"parameters": parameters, "responses": responses, "security": []any{map[string]any{"adminSession": []string{}}}}
		if path == "/auth/login" || path == "/auth/activate" {
			op["security"] = []any{}
		}
		if body != nil {
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": body}}}
		}
		item[method] = op
	}
	object := func(props map[string]any) map[string]any {
		required := []string{}
		for k := range props {
			required = append(required, k)
		}
		sort.Strings(required)
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	}
	integer := map[string]any{"type": "integer", "minimum": 1}
	text := map[string]any{"type": "string"}
	add("/auth/login", "post", "200", envelope(ref("Session")), ref("LoginInput"))
	add("/auth/activate", "post", "204", map[string]any{}, object(map[string]any{"token": text, "password": text}))
	for path, kind := range map[string]string{"me/projects": "ProjectView", "groups": "Group", "roles": "Role", "users": "Member", "me/keys": "KeyInfo", "me/audit": "AuditEvent"} {
		add("/"+path, "get", "200", page(kind), nil)
	}
	for path, kind := range map[string]string{"invitations": "Invitation", "users/status": "WorkspaceAction", "users/reset": "WorkspaceAction"} {
		add("/"+path, "post", "200", envelope(ref("InviteResult")), ref(kind))
	}
	for path, kind := range map[string]string{"groups": "Group", "roles": "Role"} {
		add("/"+path, "post", "200", envelope(ref(kind)), ref(kind))
	}
	add("/users/remove", "post", "200", envelope(ref("InviteResult")), object(map[string]any{"id": text, "group_id": text, "principal_id": text}))
	add("/me/keys", "post", "200", envelope(ref("KeyCreated")), ref("PersonalKey"))
	add("/me/revoke", "post", "204", map[string]any{}, ref("WorkspaceAction"))
	add("/me/quota", "get", "200", envelope(ref("PolicyRecord")), nil)
	add("/me/usage", "get", "200", envelope(ref("Report")), nil)
	add("/analytics", "get", "200", envelope(ref("Report")), nil)
	add("/reports", "post", "200", envelope(ref("Export")), ref("Analysis"))
	add("/reports", "get", "200", envelope(ref("Export")), nil)
	add("/auth/session", "get", "200", envelope(ref("Session")), nil)
	add("/auth/logout", "post", "204", map[string]any{}, nil)
	for _, kind := range []string{"tenants", "projects", "principals"} {
		add("/"+kind, "get", "200", page("Entity"), nil)
		add("/"+kind, "post", "201", envelope(ref("Entity")), ref("EntityInput"))
		add("/"+kind+"/{id}", "get", "200", envelope(ref("Entity")), nil)
		add("/"+kind+"/{id}", "put", "200", envelope(ref("Entity")), ref("EntityInput"))
	}
	add("/keys", "get", "200", page("KeyInfo"), nil)
	add("/keys", "post", "201", envelope(ref("KeyCreated")), ref("KeyInput"))
	add("/keys/{id}", "get", "200", envelope(ref("KeyInfo")), nil)
	add("/keys/{id}/revocation", "post", "204", map[string]any{}, object(map[string]any{"revision": integer}))
	add("/keys/{id}/rotation", "post", "201", envelope(ref("KeyCreated")), object(map[string]any{"revision": integer, "revoke_old": map[string]any{"type": "boolean"}}))
	add("/policies/{scope}/{id}", "get", "200", envelope(ref("PolicyRecord")), nil)
	add("/policies/{scope}/{id}", "put", "200", envelope(ref("PolicyRecord")), object(map[string]any{"revision": integer, "policy": ref("Policy")}))
	add("/config-revisions", "get", "200", page("Revision"), nil)
	add("/config-revisions", "post", "201", envelope(ref("Revision")), object(map[string]any{"source_revision": integer, "document": ref("Document")}))
	add("/config-revisions/{id}", "get", "200", envelope(ref("Revision")), nil)
	add("/config-revisions/{id}", "put", "200", envelope(ref("Revision")), object(map[string]any{"version": integer, "document": ref("Document")}))
	add("/config-revisions/{id}/validation", "post", "200", envelope(object(map[string]any{"valid": map[string]any{"type": "boolean"}, "warnings": map[string]any{"type": "array", "items": text}})), object(map[string]any{}))
	add("/config-revisions/{id}/publication", "post", "200", envelope(ref("State")), object(map[string]any{"version": integer, "expected_revision": integer}))
	add("/config-revisions/{id}/rollback", "post", "200", envelope(ref("State")), object(map[string]any{"expected_revision": integer}))
	add("/state", "get", "200", envelope(ref("State")), nil)
	add("/state/drain", "put", "200", envelope(ref("State")), object(map[string]any{"expected_revision": integer, "draining": map[string]any{"type": "boolean"}}))
	for path, name := range map[string]string{"provider-connections": "Connection", "quota-resources": "QuotaResource", "models": "Model", "instances": "Instance"} {
		add("/"+path, "get", "200", envelope(map[string]any{"type": "array", "items": ref(name)}), nil)
	}
	for path, name := range map[string]string{"deployments": "DeploymentView", "prices": "PriceView"} {
		add("/"+path, "get", "200", envelope(map[string]any{"type": "array", "items": ref(name)}), nil)
	}
	for path, input := range map[string]string{"models": "ModelDraftInput", "deployments": "DeploymentDraftInput", "prices": "PriceDraftInput"} {
		add("/"+path+"/{id}", "put", "200", envelope(ref("Revision")), ref(input))
	}
	for path, name := range map[string]string{"requests": "RequestRecord", "attempts": "AttemptRecord", "audit-events": "AuditEvent"} {
		add("/"+path, "get", "200", page(name), nil)
		if path != "audit-events" {
			add("/"+path+"/{id}", "get", "200", envelope(ref(name)), nil)
		}
	}
	add("/requests/{id}/attempts", "get", "200", page("AttemptRecord"), nil)
	add("/attempts/{id}/events", "get", "200", page("LedgerEvent"), nil)
	add("/attempts/{id}/reconciliations", "post", "200", envelope(ref("AttemptRecord")), object(map[string]any{"version": integer, "usage": ref("Usage"), "reason": text}))
	add("/usage", "get", "200", envelope(ref("UsageReport")), nil)
	return map[string]any{"openapi": "3.1.0", "info": map[string]any{"title": "Route Mind administration API", "version": "1.0.0", "description": "Cookie-only administration. Mutations require exact configured Origin and X-CSRF-Token. Inference keys cannot authenticate here. Amounts are USD micros; cost totals are decimal strings."}, "servers": []any{map[string]any{"url": "/admin/api/v1"}}, "paths": paths, "components": map[string]any{"schemas": schemas, "securitySchemes": map[string]any{"adminSession": map[string]any{"type": "apiKey", "in": "cookie", "name": "__Host-route_mind_admin", "description": "Development uses route_mind_admin_dev only under explicit literal-loopback HTTP."}}}}
}
