// Package main implements a code generator that creates builder pattern code from OpenAPI specification
package main

import (
	"flag"
	"fmt"
	"go/format"
	"log"
	"os"
	"sort"
	"strings"

	. "github.com/dave/jennifer/jen"
	"github.com/swaggest/openapi-go/openapi31"

	"go.clever-cloud.dev/sdk/internal/deprecation"
	"go.clever-cloud.dev/sdk/internal/gotype"
	"go.clever-cloud.dev/sdk/internal/naming"
	"go.clever-cloud.dev/sdk/internal/preview"
	"go.clever-cloud.dev/sdk/internal/spec"
)

// Config holds the generator configuration
type Config struct {
	SpecFile    string
	PreviewSpec string
	OutputFile  string
	PackageName string
}

// BuilderOperation represents an API operation
type BuilderOperation struct {
	Name        string
	Path        string
	Method      string
	Package     string
	PathParams  []Param
	QueryParams bool
	RequestBody bool
	Body        gotype.Type
	Response    gotype.Type
	Preview     string // If set, the "Preview: ..." notice of an operation the API publishes as a preview
	Deprecated  string // If set, the "Deprecated: ..." notice of an operation the document deprecates
}

type Param struct {
	Name string
	Type string
}

// BuilderNode represents a node in the builder hierarchy
type BuilderNode struct {
	Segment string
	// TypePrefix names the builder types of this node: `V4AddonProviders` for
	// `/v4/addon-providers`, whose interface is `V4AddonProvidersBuilder`. Derived once,
	// when the node is created, so that two routes whose segments spell the same
	// identifier (`/v4/console/settings`, `/v4/console-settings`) get two type names
	// rather than one declared twice.
	TypePrefix string
	IsParam    bool
	ParamName  string
	ParamType  string
	Children   map[string]*BuilderNode
	Operations []BuilderOperation
}

func main() {
	config := parseFlags()

	log.Printf("🚀 Starting builder generation from %s", config.SpecFile)

	// Parse OpenAPI specification
	spec, err := parseOpenAPISpec(config.SpecFile, config.PreviewSpec)
	if err != nil {
		log.Fatalf("Failed to parse OpenAPI spec: %v", err)
	}

	// Extract operations from spec
	operations := extractOperations(spec)
	log.Printf("Found %d operations", len(operations))

	// Build path tree
	root := buildPathTree(operations)

	// Generate builder code
	if err := generateBuilderCode(root, config); err != nil {
		log.Fatalf("Failed to generate builder code: %v", err)
	}

	log.Printf("✅ Successfully generated builder code in %s", config.OutputFile)
}

func parseFlags() *Config {
	config := &Config{}

	flag.StringVar(&config.SpecFile, "spec", "openapi.json", "Path to OpenAPI specification file")
	flag.StringVar(&config.PreviewSpec, "preview-spec", "", "Path to the OpenAPI specification file of the preview operations, none when empty")
	flag.StringVar(&config.OutputFile, "output", "../../builder.go", "Output file for generated builder")
	flag.StringVar(&config.PackageName, "package", "sdk", "Go package name")
	flag.Parse()

	return config
}

func parseOpenAPISpec(specFile, previewSpecFile string) (*openapi31.Spec, error) {
	var previews []string
	if previewSpecFile != "" {
		previews = append(previews, previewSpecFile)
	}
	document, report, err := spec.Load(specFile, previews...)
	if err != nil {
		return nil, err
	}
	log.Printf("Loaded %s: %s", strings.Join(append([]string{specFile}, previews...), " and "), report)
	return document, nil
}

func extractOperations(spec *openapi31.Spec) []BuilderOperation {
	var operations []BuilderOperation

	if spec.Paths == nil {
		return operations
	}

	// Sort paths alphabetically for consistent output
	var paths []string
	for path := range spec.Paths.MapOfPathItemValues {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, path := range paths {
		pathItem := spec.Paths.MapOfPathItemValues[path]
		// Process each HTTP method in sorted order
		methodOrder := []string{"DELETE", "GET", "PATCH", "POST", "PUT"}
		methodOps := map[string]*openapi31.Operation{
			"GET":    pathItem.Get,
			"POST":   pathItem.Post,
			"PUT":    pathItem.Put,
			"DELETE": pathItem.Delete,
			"PATCH":  pathItem.Patch,
		}

		for _, method := range methodOrder {
			op := methodOps[method]
			if op == nil {
				continue
			}

			// Ids are unique and x-service is set on every operation: spec.Load saw to it.
			operationID := ""
			if op.ID != nil {
				operationID = *op.ID
			}
			xService, _ := op.MapOfAnything["x-service"].(string)
			packageName := naming.OperationPackage(operationID, xService, path, op.Tags)
			if packageName == "" {
				log.Fatalf("%s %s (%s): no x-service and no tag to name a package after", method, path, operationID)
			}

			// Extract parameters
			var pathParams []Param
			hasQueryParams := false

			for _, paramOrRef := range op.Parameters {
				param := paramOrRef.Parameter
				if param == nil {
					continue
				}
				if string(param.In) == "path" {
					pathParams = append(pathParams, Param{
						Name: param.Name,
						Type: schemaMapToGoType(param.Schema),
					})
				} else if string(param.In) == "query" {
					hasQueryParams = true
				}
			}

			// Request body and response: one derivation shared with the services generator.
			functionName := naming.FunctionName(operationID)
			body := gotype.None
			if op.RequestBody != nil && op.RequestBody.RequestBody != nil {
				body = gotype.Body(op.RequestBody.RequestBody.Content, functionName)
			}
			response := gotype.Unknown
			if op.Responses != nil {
				for _, statusCode := range []string{"200", "201", "202", "204"} {
					if respOrRef, ok := op.Responses.MapOfResponseOrReferenceValues[statusCode]; ok {
						if resp := respOrRef.Response; resp != nil {
							response = gotype.Response(resp.Content, functionName)
						}
						break
					}
				}
			}

			description := ""
			if op.Description != nil {
				description = *op.Description
			}
			previewNotice := ""
			if preview.Marked(op.MapOfAnything) {
				description, previewNotice = preview.Split(description)
			}
			notice := ""
			if op.Deprecated != nil && *op.Deprecated {
				_, notice = deprecation.Split(description)
			}

			operations = append(operations, BuilderOperation{
				Name:        functionName,
				Path:        path,
				Method:      method,
				Package:     packageName,
				PathParams:  pathParams,
				QueryParams: hasQueryParams,
				RequestBody: !body.IsNone(),
				Body:        body,
				Response:    response,
				Preview:     previewNotice,
				Deprecated:  notice,
			})
		}
	}

	return operations
}

// Helper functions to extract values from map[string]any schemas
func getSchemaRef(schema map[string]any) string {
	if ref, ok := schema["$ref"].(string); ok {
		return ref
	}
	return ""
}

func getSchemaType(schema map[string]any) string {
	if t, ok := schema["type"].(string); ok {
		return t
	}
	return ""
}

func getSchemaFormat(schema map[string]any) string {
	if f, ok := schema["format"].(string); ok {
		return f
	}
	return ""
}

func getSchemaItemsRef(schema map[string]any) string {
	if items, ok := schema["items"].(map[string]any); ok {
		return getSchemaRef(items)
	}
	return ""
}

func schemaMapToGoType(schema map[string]any) string {
	// Handle $ref
	if ref := getSchemaRef(schema); ref != "" {
		parts := strings.Split(ref, "/")
		if len(parts) > 0 {
			modelName := parts[len(parts)-1]
			switch strings.ToLower(modelName) {
			case "string", "int", "int64", "float64", "bool", "any":
				return strings.ToLower(modelName)
			default:
				return "*models." + toGoStructName(modelName)
			}
		}
	}

	// Handle array
	schemaType := getSchemaType(schema)
	if schemaType == "array" {
		if items, ok := schema["items"].(map[string]any); ok {
			itemType := schemaMapToGoType(items)
			return "[]" + itemType
		}
	}

	// Map basic types
	switch schemaType {
	case "string":
		return "string"
	case "integer":
		if getSchemaFormat(schema) == "int64" {
			return "int64"
		}
		return "int"
	case "number":
		return "float64"
	case "boolean":
		return "bool"
	default:
		return "any"
	}
}

// schemaMapToGoTypeForResponse is like schemaMapToGoType but returns "any" for
// non-model types to match what services generate
// typePrefix is the TypePrefix of a node: its parent's followed by the segment in
// PascalCase. When another node already took that name — `/v4/console/settings` and
// `/v4/console-settings` both spell `V4ConsoleSettings` — the segment is kept as one word
// (`V4Consolesettings`), and failing that numbered. The accessor method keeps the
// PascalCase spelling either way; only the type's name has to be unique.
func typePrefix(parent, segment string, taken map[string]bool) string {
	candidates := []string{
		parent + toPascalCase(segment),
		parent + toPascalCase(strings.NewReplacer("-", "", "_", "", ".", "").Replace(segment)),
	}
	for _, candidate := range candidates {
		if !taken[candidate] {
			taken[candidate] = true
			return candidate
		}
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s%d", candidates[0], i)
		if !taken[candidate] {
			taken[candidate] = true
			return candidate
		}
	}
}

func buildPathTree(operations []BuilderOperation) *BuilderNode {
	root := &BuilderNode{
		Segment:  "root",
		Children: make(map[string]*BuilderNode),
	}
	typePrefixes := map[string]bool{}

	for _, op := range operations {
		// Parse path segments
		segments := strings.Split(strings.Trim(op.Path, "/"), "/")

		current := root
		for i, segment := range segments {
			// Check if this is a path parameter
			isParam := strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")

			var key string
			var paramName string
			var paramType string

			// A compound segment mixes a parameter with literal text or holds two of them —
			// `{bid}.pdf` and `{type}-{version}` are both real routes. The builder models one
			// path slot per parameter and cannot express either, and the two cases do not even
			// share a calling convention: `.pdf` is a suffix the caller should not type, while
			// `{type}-{version}` is two values joined by a dash. Rather than invent a semantic,
			// the route is left out of the fluent builder — it stays fully available through the
			// level-1 services API, which formats the path correctly.
			if strings.Count(segment, "{") > 1 ||
				(strings.Contains(segment, "{") &&
					!(strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}"))) {
				log.Printf("Note: %s is not exposed in the fluent builder (compound path segment %q); use the services API",
					op.Path, segment)
				// Breaking before the last segment is what drops the route: the operation is
				// only recorded once the walk reaches it.
				break
			}

			if isParam {
				// Extract parameter name from {paramName}
				paramName = strings.Trim(segment, "{}")

				// Find parameter type from operation
				paramType = "string" // default
				for _, p := range op.PathParams {
					if p.Name == paramName {
						paramType = p.Type
						break
					}
				}

				// Use ":param" as key for all parameters at this position
				key = ":" + paramName
			} else {
				key = segment
			}

			// Get or create child node
			child, exists := current.Children[key]
			if !exists {
				child = &BuilderNode{
					Segment:    segment,
					TypePrefix: typePrefix(current.TypePrefix, segment, typePrefixes),
					IsParam:    isParam,
					ParamName:  paramName,
					ParamType:  paramType,
					Children:   make(map[string]*BuilderNode),
				}
				current.Children[key] = child
			}

			current = child

			// If this is the last segment, add the operation
			if i == len(segments)-1 {
				current.Operations = append(current.Operations, op)
			}
		}
	}

	return root
}

func generateBuilderCode(root *BuilderNode, config *Config) error {
	// Create file
	f := NewFile(config.PackageName)

	// Add file comment
	f.Comment("Code generated by generate-builder. DO NOT EDIT.")

	// Collect unique service packages from all versions
	packages := make(map[string]bool)

	// Generate builders for each API version that exists
	versions := []struct {
		path   string
		prefix string
	}{
		{"v2", "V2"},
		{"v4", "V4"},
	}

	for _, version := range versions {
		if versionNode, ok := root.Children[version.path]; ok {
			collectPackages(versionNode, packages)
			// Generate builders recursively for this version
			generateBuilderNodes(f, versionNode, version.prefix, []FieldInfo{{Name: "sdk", Type: Op("*").Id("sdkImpl")}}, packages)
		}
	}

	// Render to buffer first to fix Jen spacing issues
	var buf strings.Builder
	f.NoFormat = true // Get raw output without formatting
	err := f.Render(&buf)
	if err != nil {
		return fmt.Errorf("failed to render: %w", err)
	}

	// Fix spacing issues in array pointer types: "[] *" -> "[]*"
	fixed := strings.ReplaceAll(buf.String(), "] *", "]*")
	// Fix spacing issues in regular pointers: "( *" -> "(*"
	fixed = strings.ReplaceAll(fixed, "( *", "(*")
	// Fix spacing issues after commas: ",(" -> ", ("
	fixed = strings.ReplaceAll(fixed, ",(", ", (")

	// Format with gofmt
	formatted, err := format.Source([]byte(fixed))
	if err != nil {
		// Save the unformatted version for debugging
		os.WriteFile(config.OutputFile+".unformatted", []byte(fixed), 0644)
		return fmt.Errorf("failed to format (saved to %s.unformatted): %w", config.OutputFile, err)
	}

	// Write to file
	err = os.WriteFile(config.OutputFile, formatted, 0644)
	if err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}

	return nil
}

func collectPackages(node *BuilderNode, packages map[string]bool) {
	for _, op := range node.Operations {
		packages[op.Package] = true
	}
	for _, child := range node.Children {
		collectPackages(child, packages)
	}
}

type FieldInfo struct {
	Name string
	Type *Statement
}

func generateBuilderNodes(f *File, node *BuilderNode, prefix string, parentFields []FieldInfo, packages map[string]bool) {
	builderName := prefix + "Builder"
	implName := strings.ToLower(string(prefix[0])) + prefix[1:] + "BuilderImpl"

	// Start with parent fields
	fieldInfos := make([]FieldInfo, len(parentFields))
	copy(fieldInfos, parentFields)

	// Collect methods for interface
	var interfaceMethods []Code

	// Methods for child nodes
	for _, child := range sortedChildren(node.Children) {
		childPrefix := child.TypePrefix

		if child.IsParam {
			// Parameter method
			paramName := toCamelCase(child.ParamName)
			paramType := parseGoType(child.ParamType)

			interfaceMethods = append(interfaceMethods,
				Id(toPascalCase(child.ParamName)).Params(Id(paramName).Add(paramType)).Id(childPrefix+"Builder"))
		} else {
			// Static segment method
			interfaceMethods = append(interfaceMethods,
				Id(toPascalCase(child.Segment)).Params().Id(childPrefix+"Builder"))
		}
	}

	// Methods for operations
	for _, op := range node.Operations {
		// Build method signature
		params := []Code{Id("ctx").Qual("context", "Context")}

		inline := func(name string) Code { return Qual("go.clever-cloud.dev/sdk/services/"+op.Package, name) }
		if op.RequestBody {
			params = append(params, Id("request").Add(op.Body.Code(inline)))
		}

		if op.QueryParams {
			params = append(params, Id("opts").Op("...").Qual("go.clever-cloud.dev/sdk/services/"+op.Package, "Option"))
		}

		returnType := Qual("go.clever-cloud.dev/client", "Response").Types(op.Response.Code(inline))

		// Add method to interface. Callers reach an operation through it, so the notice of a
		// preview or deprecated one is written here as well as on the implementation.
		if op.Preview != "" {
			interfaceMethods = append(interfaceMethods, Comment(op.Preview))
		}
		if op.Preview != "" && op.Deprecated != "" {
			interfaceMethods = append(interfaceMethods, Comment(""))
		}
		if op.Deprecated != "" {
			interfaceMethods = append(interfaceMethods, Comment(op.Deprecated))
		}
		method := Id(op.Name).Params(params...).Add(returnType)
		interfaceMethods = append(interfaceMethods, method)
	}

	// Generate interface
	f.Comment(fmt.Sprintf("%s provides access to operations", builderName))
	f.Type().Id(builderName).Interface(interfaceMethods...)
	f.Line()

	// Generate implementation struct
	structFields := []Code{}
	for _, field := range fieldInfos {
		structFields = append(structFields, Id(field.Name).Add(field.Type))
	}
	f.Comment(fmt.Sprintf("%s implements %s", implName, builderName))
	f.Type().Id(implName).Struct(structFields...)
	f.Line()

	// Generate constructor
	constructorParams := []Code{}
	for _, field := range fieldInfos {
		constructorParams = append(constructorParams, Id(field.Name).Add(field.Type))
	}

	constructorBody := Dict{}
	for _, field := range fieldInfos {
		constructorBody[Id(field.Name)] = Id(field.Name)
	}

	f.Comment(fmt.Sprintf("new%s creates a new %s", builderName, builderName))
	f.Func().Id("new" + builderName).Params(constructorParams...).Id(builderName).Block(
		Return(Op("&").Id(implName).Values(constructorBody)))
	f.Line()

	// Generate method implementations for child nodes
	for _, child := range sortedChildren(node.Children) {
		childPrefix := child.TypePrefix

		if child.IsParam {
			// Parameter method
			paramName := toCamelCase(child.ParamName)
			paramType := parseGoType(child.ParamType)

			// Build call args - skip field if it has the same name as the new param
			// (handles duplicate param names in paths like /databases/{objectId}/schemas/{objectId})
			callArgs := []Code{}
			for _, field := range fieldInfos {
				if field.Name != paramName {
					callArgs = append(callArgs, Id("b").Dot(field.Name))
				}
			}
			callArgs = append(callArgs, Id(paramName))

			f.Comment(fmt.Sprintf("%s returns builder for %s", toPascalCase(child.ParamName), paramName))
			f.Func().Params(Id("b").Op("*").Id(implName)).Id(toPascalCase(child.ParamName)).
				Params(Id(paramName).Add(paramType)).Id(childPrefix + "Builder").Block(
				Return(Id("new" + childPrefix + "Builder").Call(callArgs...)))
			f.Line()
		} else {
			// Static segment method
			callArgs := []Code{}
			for _, field := range fieldInfos {
				callArgs = append(callArgs, Id("b").Dot(field.Name))
			}

			f.Comment(fmt.Sprintf("%s returns %s builder", toPascalCase(child.Segment), toPascalCase(child.Segment)))
			f.Func().Params(Id("b").Op("*").Id(implName)).Id(toPascalCase(child.Segment)).
				Params().Id(childPrefix + "Builder").Block(
				Return(Id("new" + childPrefix + "Builder").Call(callArgs...)))
			f.Line()
		}
	}

	// Generate method implementations for operations
	for _, op := range node.Operations {
		// Build method signature
		params := []Code{Id("ctx").Qual("context", "Context")}
		callParams := []Code{Id("ctx"), Id("b").Dot("sdk").Dot("Client").Call(), Id("b").Dot("sdk").Dot("Tracer").Call()}

		// Add path params from stored fields (skip sdk field)
		for _, field := range fieldInfos {
			if field.Name != "sdk" {
				callParams = append(callParams, Id("b").Dot(field.Name))
			}
		}

		inline := func(name string) Code { return Qual("go.clever-cloud.dev/sdk/services/"+op.Package, name) }
		if op.RequestBody {
			params = append(params, Id("request").Add(op.Body.Code(inline)))
			callParams = append(callParams, Id("request"))
		}

		if op.QueryParams {
			params = append(params, Id("opts").Op("...").Qual("go.clever-cloud.dev/sdk/services/"+op.Package, "Option"))
			callParams = append(callParams, Id("opts").Op("..."))
		}

		returnType := Qual("go.clever-cloud.dev/client", "Response").Types(op.Response.Code(inline))

		f.Comment(fmt.Sprintf("%s calls %s.%s", op.Name, op.Package, op.Name))
		if op.Preview != "" {
			f.Comment("")
			f.Comment(op.Preview)
		}
		if op.Deprecated != "" {
			f.Comment("")
			f.Comment(op.Deprecated)
		}
		f.Func().Params(Id("b").Op("*").Id(implName)).Id(op.Name).
			Params(params...).Add(returnType).Block(
			Return(Qual("go.clever-cloud.dev/sdk/services/"+op.Package, op.Name).Call(callParams...)))
		f.Line()
	}

	// Recursively generate child builders
	for _, child := range sortedChildren(node.Children) {
		childPrefix := child.TypePrefix

		// Prepare fields for child builder
		childFields := make([]FieldInfo, len(fieldInfos))
		copy(childFields, fieldInfos)

		// If child is a parameter, add it to the fields
		if child.IsParam {
			paramName := toCamelCase(child.ParamName)
			fieldExists := false
			for _, existing := range childFields {
				if existing.Name == paramName {
					fieldExists = true
					break
				}
			}
			if !fieldExists {
				childFields = append(childFields, FieldInfo{
					Name: paramName,
					Type: parseGoType(child.ParamType),
				})
			}
		}

		generateBuilderNodes(f, child, childPrefix, childFields, packages)
	}
}

func sortedChildren(children map[string]*BuilderNode) []*BuilderNode {
	var keys []string
	for k := range children {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var result []*BuilderNode
	for _, k := range keys {
		result = append(result, children[k])
	}
	return result
}

func parseGoType(typeName string) *Statement {
	// Handle pointer types
	if after, ok := strings.CutPrefix(typeName, "*"); ok {
		return Op("*").Add(parseGoType(after))
	}

	// Handle array types
	if elementType, ok := strings.CutPrefix(typeName, "[]"); ok {
		return Index().Add(parseGoType(elementType))
	}

	// Map basic types
	switch typeName {
	case "string":
		return String()
	case "int":
		return Int()
	case "int64":
		return Int64()
	case "float64":
		return Float64()
	case "bool":
		return Bool()
	case "any":
		return Any()
	default:
		return Id(typeName)
	}
}

func toPascalCase(s string) string {
	return naming.PascalCase(s)
}

func toGoStructName(name string) string {
	return naming.StructName(name)
}

// toPascalCaseForTypes converts schema names to PascalCase for type names
// Must match the logic in generate-models/main.go
func toPascalCaseForTypes(s string) string {
	// Handle special cases and clean input
	s = strings.ReplaceAll(s, ".", "_DOT_")
	s = strings.ReplaceAll(s, "+", "_PLUS_")
	s = strings.ReplaceAll(s, "*", "_STAR_")
	s = strings.ReplaceAll(s, "/", "_SLASH_")

	// Check if string contains separators (underscore, hyphen, space)
	hasSeparators := strings.ContainsAny(s, "_- ")

	if !hasSeparators {
		// No separators - assume already in PascalCase or single word
		// Just ensure first letter is uppercase
		if len(s) > 0 {
			return strings.ToUpper(s[:1]) + s[1:]
		}
		return s
	}

	// Split on underscores, hyphens, and spaces
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '_' || r == '-' || r == ' '
	})

	for i, part := range parts {
		if len(part) > 0 {
			// Capitalize first letter of each part
			parts[i] = strings.ToUpper(part[:1]) + strings.ToLower(part[1:])
		}
	}

	result := strings.Join(parts, "")

	// Ensure it starts with a letter or underscore (valid Go identifier)
	if len(result) > 0 && (result[0] >= '0' && result[0] <= '9') {
		result = "_" + result
	}

	return result
}

func toCamelCase(s string) string {
	// Remove special characters and convert to camelCase
	s = strings.Trim(s, "{}")
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, ".", "_")

	// Split by underscore
	parts := strings.Split(s, "_")

	result := ""
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == 0 {
			// First part stays lowercase
			result += strings.ToLower(part)
		} else {
			// Subsequent parts capitalize first letter
			result += strings.ToUpper(part[:1]) + strings.ToLower(part[1:])
		}
	}

	result = fixIDSuffixes(result)

	// Check for reserved keywords and append underscore
	reserved := map[string]bool{
		"break": true, "case": true, "chan": true, "const": true, "continue": true,
		"default": true, "defer": true, "else": true, "fallthrough": true, "for": true,
		"func": true, "go": true, "goto": true, "if": true, "import": true,
		"interface": true, "map": true, "package": true, "range": true, "return": true,
		"select": true, "struct": true, "switch": true, "type": true, "var": true,
	}
	if reserved[result] {
		result += "_"
	}

	return result
}

func fixIDSuffixes(s string) string {
	return naming.FixIDSuffixes(s)
}
