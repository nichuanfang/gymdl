// Package musicinfo shares bounded web evidence lookup across music features.
package musicinfo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nichuanfang/gymdl/internal/aichat"
)

func SearchTool(tools []aichat.Tool) (aichat.Tool, string, bool) {
	for _, tool := range tools {
		if !isSearchTool(tool) || tool.Run == nil {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		if len(properties) == 0 {
			continue
		}
		for _, candidate := range []string{"query", "search_query", "searchquery", "search_text", "q", "keywords"} {
			for name := range properties {
				if strings.EqualFold(name, candidate) {
					return tool, name, true
				}
			}
		}
		if len(properties) == 1 {
			for name := range properties {
				return tool, name, true
			}
		}
		for name, raw := range properties {
			property, _ := raw.(map[string]any)
			description, _ := property["description"].(string)
			if strings.Contains(strings.ToLower(description), "search query") || strings.Contains(strings.ToLower(description), "搜索词") {
				return tool, name, true
			}
		}
	}

	return aichat.Tool{}, "", false
}

func isSearchTool(tool aichat.Tool) bool {
	name := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToLower(tool.Name))
	if strings.Contains(name, "websearch") {
		return true
	}
	description := strings.ToLower(tool.Description)
	for _, phrase := range []string{"web search", "search the web", "search web", "网页搜索", "网络搜索"} {
		if strings.Contains(description, phrase) {
			return true
		}
	}
	return false
}

func Search(ctx context.Context, tools []aichat.Tool, query string) (string, error) {
	tool, queryField, ok := SearchTool(tools)
	if !ok {
		return "", errors.New("WebSearch MCP 工具未配置或参数不兼容")
	}
	args := map[string]any{queryField: query}
	for _, required := range requiredToolFields(tool.Parameters["required"]) {
		if required == queryField {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		property, _ := properties[required].(map[string]any)
		if value, exists := property["default"]; exists {
			args[required] = value
			continue
		}
		return "", fmt.Errorf("WebSearch MCP 工具还要求未支持的参数 %q", required)
	}
	result, err := tool.Run(ctx, args)
	if err != nil {
		return "", fmt.Errorf("调用 WebSearch MCP 工具失败: %w", err)
	}
	if len(result) > 128<<10 {
		return "", errors.New("WebSearch 返回资料过长")
	}
	result = strings.TrimSpace(result)
	if result == "" {
		return "", errors.New("WebSearch MCP 没有返回搜索资料")
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal([]byte(result), &envelope) == nil {
		var isError bool
		_ = json.Unmarshal(envelope["is_error"], &isError)
		if isError || (len(envelope["error"]) > 0 && string(envelope["error"]) != "null") {
			return "", errors.New("WebSearch MCP 返回错误")
		}
		if content := envelope["content"]; len(content) > 0 {
			var text string
			if json.Unmarshal(content, &text) == nil && strings.TrimSpace(text) == "" {
				return "", errors.New("WebSearch MCP 没有返回搜索资料")
			}
		}
	}
	return result, nil
}

func requiredToolFields(raw any) []string {
	switch values := raw.(type) {
	case []string:
		return values
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if name, ok := value.(string); ok {
				result = append(result, name)
			}
		}
		return result
	default:
		return nil
	}
}
