package xpath

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/antchfx/jsonquery"
	path "github.com/antchfx/xpath"
)

type jsonDocument struct{}

func (*jsonDocument) Parse(buf []byte) (dataNode, error) {
	return jsonquery.Parse(strings.NewReader(string(buf)))
}

func (d *jsonDocument) QueryAll(node dataNode, expr string) ([]dataNode, error) {
	// If this panics it's a programming error as we changed the document type while processing
	native, err := jsonquery.QueryAll(node.(*jsonquery.Node), expr)
	if err != nil {
		return nil, err
	}
	if len(native) == 0 {
		if fallback := d.fallbackQuery(expr); fallback != expr {
			native, err = jsonquery.QueryAll(node.(*jsonquery.Node), fallback)
			if err != nil {
				return nil, err
			}
		}
	}

	nodes := make([]dataNode, 0, len(native))
	for _, n := range native {
		nodes = append(nodes, n)
	}
	return nodes, nil
}

var jsonArrayIndexPattern = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.-]*)[[:space:]]*\[[[:space:]]*([1-9][0-9]*)[[:space:]]*\]`)

// fallbackQuery provides array element access without changing queries that
// already work with jsonquery's array-container representation. JSON arrays
// have a named container but unnamed element children, so indexed access needs
// an additional child step. The name predicate prevents ordinary object
// children from matching the fallback. Quoted literals are left untouched.
func (*jsonDocument) fallbackQuery(expr string) string {
	var fallback strings.Builder
	for len(expr) > 0 {
		quote := strings.IndexAny(expr, `"'`)
		if quote < 0 {
			fallback.WriteString(rewriteJSONArrayIndices(expr))
			break
		}

		fallback.WriteString(rewriteJSONArrayIndices(expr[:quote]))
		delimiter := expr[quote]
		fallback.WriteByte(delimiter)
		expr = expr[quote+1:]

		end := strings.IndexByte(expr, delimiter)
		if end < 0 {
			fallback.WriteString(expr)
			break
		}
		fallback.WriteString(expr[:end+1])
		expr = expr[end+1:]
	}
	return fallback.String()
}

func rewriteJSONArrayIndices(expr string) string {
	return jsonArrayIndexPattern.ReplaceAllString(expr, `${1}/*[${2}][local-name()='']`)
}

// fallbackNodeQueries returns node-set companions for every indexed path in
// arbitrary scalar expressions. Quotes and predicate contents are respected.
func (*jsonDocument) fallbackNodeQueries(expr string) []indexedXPathPath {
	quoted := make([]bool, len(expr))
	var delimiter byte
	for i, c := range []byte(expr) {
		if delimiter != 0 {
			quoted[i] = true
			if c == delimiter {
				delimiter = 0
			}
		} else if c == '\'' || c == '"' {
			delimiter = c
			quoted[i] = true
		}
	}

	matches := jsonArrayIndexPattern.FindAllStringSubmatchIndex(expr, -1)
	queries := make([]indexedXPathPath, 0, len(matches))
	for _, match := range matches {
		tokenStart, tokenEnd := match[0], match[1]
		start, end := tokenStart, tokenEnd
		if quoted[start] {
			continue
		}
		for start > 0 && !quoted[start-1] && !xpathExpressionBoundary(expr, start-1) {
			start--
		}
		depth := 0
		for end < len(expr) {
			if quoted[end] {
				end++
				continue
			}
			if depth == 0 && xpathExpressionBoundary(expr, end) {
				break
			}
			switch expr[end] {
			case '[':
				depth++
			case ']':
				depth--
			}
			end++
		}
		queries = append(queries, indexedXPathPath{
			query:      strings.TrimSpace(expr[start:end]),
			queryStart: start + len(expr[start:end]) - len(strings.TrimLeft(expr[start:end], " \t\r\n")),
			start:      tokenStart,
			end:        tokenEnd,
		})
	}
	return queries
}

func xpathExpressionBoundary(expr string, index int) bool {
	c := expr[index]
	switch c {
	case '(', ')', ',', '=', '<', '>', '+', '|', ' ', '\t', '\r', '\n':
		return true
	case '-':
		return index+1 < len(expr) && expr[index+1] == '/'
	case '*':
		if index > 0 && expr[index-1] == '/' {
			return false // Wildcard path step.
		}
		return index+1 < len(expr) && (expr[index+1] == '/' || ('0' <= expr[index+1] && expr[index+1] <= '9'))
	default:
		return false
	}
}

func (*jsonDocument) CreateXPathNavigator(node dataNode) path.NodeNavigator {
	// If this panics it's a programming error as we changed the document type while processing
	return jsonquery.CreateXPathNavigator(node.(*jsonquery.Node))
}

func (d *jsonDocument) GetNodePath(node, relativeTo dataNode, sep string) string {
	names := make([]string, 0)

	// If these panic it's a programming error as we changed the document type while processing
	nativeNode := node.(*jsonquery.Node)
	nativeRelativeTo := relativeTo.(*jsonquery.Node)

	// Climb up the tree and collect the node names
	n := nativeNode.Parent
	for n != nil && n != nativeRelativeTo {
		nodeName := d.GetNodeName(n, sep, false)
		names = append(names, nodeName)
		n = n.Parent
	}

	if len(names) < 1 {
		return ""
	}

	// Construct the nodes
	nodepath := ""
	for _, name := range names {
		nodepath = name + sep + nodepath
	}

	return nodepath[:len(nodepath)-1]
}

func (d *jsonDocument) GetNodeName(node dataNode, sep string, withParent bool) string {
	// If this panics it's a programming error as we changed the document type while processing
	nativeNode := node.(*jsonquery.Node)

	name := nativeNode.Data

	// Check if the node is part of an array. If so, determine the index and
	// concatenate the parent name and the index.
	kind := reflect.Invalid
	if nativeNode.Parent != nil && nativeNode.Parent.Value() != nil {
		kind = reflect.TypeOf(nativeNode.Parent.Value()).Kind()
	}

	switch kind {
	case reflect.Slice, reflect.Array:
		// Determine the index for array elements
		if name == "" && nativeNode.Parent != nil && withParent {
			name = nativeNode.Parent.Data + sep
		}
		return name + d.index(nativeNode)
	}

	return name
}

func (*jsonDocument) OutputXML(node dataNode) string {
	native := node.(*jsonquery.Node)
	return native.OutputXML()
}

func (*jsonDocument) index(node *jsonquery.Node) string {
	idx := 0

	for n := node; n.PrevSibling != nil; n = n.PrevSibling {
		idx++
	}

	return strconv.Itoa(idx)
}
