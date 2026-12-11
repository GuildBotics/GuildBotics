package host

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
)

const memberTool = "guildbotics_member"

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func mcp(w http.ResponseWriter, r *http.Request, data jsontext.Value, broker *Broker) {
	var req struct {
		ID     jsontext.Value `json:"id"`
		Method string         `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments jsontext.Value `json:"arguments"`
		} `json:"params"`
	}
	_ = json.Unmarshal(data, &req)
	answer := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		answer["result"] = map[string]any{
			"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": "guildbotics-member", "version": "1"},
		}
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
		return
	case "tools/list":
		answer["result"] = jsontext.Value(`{"tools":[{"name":"guildbotics_member","description":"Run a trusted member capability.","inputSchema":{"type":"object","properties":{"arguments":{"type":"array","items":{"type":"string"}},"stdin":{"type":"string"},"turn_grant":{"type":"string"}},"required":["arguments","turn_grant"],"additionalProperties":false}}]}`)
	case "tools/call":
		var member MemberRequest
		switch {
		case req.Params.Name != memberTool:
			answer["error"] = rpcError{-32601, "Unknown method."}
		case json.Unmarshal(req.Params.Arguments, &member, json.RejectUnknownMembers(true)) != nil ||
			member.Arguments == nil || member.TurnGrant == "":
			answer["error"] = rpcError{-32602, "Invalid tool arguments."}
		default:
			result := refused("closed")
			if broker != nil {
				result = broker.Execute(r.Context(), member)
			}
			body, _ := json.Marshal(result)
			answer["result"] = map[string]any{
				"content": []map[string]string{{"type": "text", "text": string(body)}}, "isError": false,
			}
		}
	default:
		answer["error"] = rpcError{-32601, "Unknown method."}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, answer)
}
