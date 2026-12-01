package llm

import (
	"context"
	"errors"
)

var (
	connectionPrompt = MustPrompt("connection_test", 1)
	connectionSchema = MustSchema("connection_test", `{
		"type": "object",
		"properties": {"reply": {"type": "string", "enum": ["ok"]}},
		"required": ["reply"],
		"additionalProperties": false
	}`)
)

// ConnectionMessage is the only content a connection test sends: fixed and
// synthetic, never a work or a record.
const ConnectionMessage = "Connection test. Reply ok."

// TestConnection sends the fixed message with the fast model and checks the
// structured reply. Disabled or unconfigured clients send nothing.
func (c *Client) TestConnection(ctx context.Context) (Result, error) {
	_, res, err := Decode(ctx, c, Request{
		Prompt: connectionPrompt, Profile: Fast, Schema: connectionSchema, Input: ConnectionMessage,
	}, func(v struct {
		Reply string `json:"reply"`
	}) error {
		if v.Reply != "ok" {
			return errors.New("unexpected reply")
		}
		return nil
	})
	return res, err
}
