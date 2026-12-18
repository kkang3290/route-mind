package transport

import (
	"context"
	"github.com/kkang3290/route-mind/pkg/llm"
	"github.com/kkang3290/route-mind/pkg/llm/protocol"
	"io"
)

func (c *Client) SupportsEmbeddings() bool { return c.format == "openai" }

func (c *Client) Embed(ctx context.Context, r llm.EmbeddingRequest) (llm.EmbeddingResponse, error) {
	if c.format != "openai" {
		return llm.EmbeddingResponse{}, llm.Invalid("this provider profile does not support embeddings")
	}
	data, e := protocol.EncodeEmbeddingRequest(r)
	if e != nil {
		return llm.EmbeddingResponse{}, e
	}
	result, e := c.postJSON(ctx, "/embeddings", data, false)
	if e != nil {
		return llm.EmbeddingResponse{UpstreamRequestID: result.requestID}, e
	}
	defer result.cleanup()
	data, e = io.ReadAll(io.LimitReader(result.body, (8<<20)+1))
	if e != nil {
		return llm.EmbeddingResponse{UpstreamRequestID: result.requestID}, c.readError(ctx, e)
	}
	if len(data) > 8<<20 {
		return llm.EmbeddingResponse{UpstreamRequestID: result.requestID}, llm.ProtocolError("embedding response body exceeds limit")
	}
	out, e := protocol.DecodeEmbeddingResponse(r, data)
	out.UpstreamRequestID = result.requestID
	return out, e
}
