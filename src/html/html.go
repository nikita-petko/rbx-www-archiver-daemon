package html

import (
	"bytes"
	"strings"

	gohtml "golang.org/x/net/html"
)

func Parse(data []byte) (*gohtml.Node, error) {
	return gohtml.Parse(bytes.NewReader(data))
}

func FindFirst(root *gohtml.Node, tag string) *gohtml.Node {
	if root == nil {
		return nil
	}

	if root.Type == gohtml.ElementNode && strings.EqualFold(root.Data, tag) {
		return root
	}

	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if found := FindFirst(child, tag); found != nil {
			return found
		}
	}

	return nil
}

func FindAll(root *gohtml.Node, tag string) []*gohtml.Node {
	var nodes []*gohtml.Node
	if root == nil {
		return nodes
	}

	if root.Type == gohtml.ElementNode && strings.EqualFold(root.Data, tag) {
		nodes = append(nodes, root)
	}

	for child := root.FirstChild; child != nil; child = child.NextSibling {
		nodes = append(nodes, FindAll(child, tag)...)
	}

	return nodes
}

func Attribute(node *gohtml.Node, name string) (string, bool) {
	if node == nil {
		return "", false
	}

	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, name) {
			return attribute.Val, true
		}
	}

	return "", false
}
