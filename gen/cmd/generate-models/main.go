// Package main implements a code generator that creates Go models from OpenAPI specifications
package main

import (
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	. "github.com/dave/jennifer/jen"
	"github.com/swaggest/openapi-go/openapi31"

	"go.clever-cloud.dev/sdk/internal/deprecation"
	"go.clever-cloud.dev/sdk/internal/gotype"
	"go.clever-cloud.dev/sdk/internal/preview"
	"go.clever-cloud.dev/sdk/internal/spec"
)

// Configuration for the generator
type Config struct {
	SpecFile    string
	PreviewSpec string
	OutputDir   string
	PackageName string
}

// ModelField represents a field in a generated model
type ModelField struct {
	Name       string
	Type       string
	JSONTag    string
	Comment    string
	Deprecated string // If set, the "Deprecated: ..." notice of a field the document deprecates
	IsRequired bool
	IsPointer  bool
	ConstValue string // If set, this field has a const value
}

// ModelStruct represents a Go struct to be generated
type ModelStruct struct {
	Name        string
	Comment     string
	Preview     string // If set, the "Preview: ..." notice of a type only preview operations use
	Fields      []ModelField
	IsEnum      bool
	EnumValues  []string
	EnumType    string
	IsTypeAlias bool
	AliasType   string
	IsUnion     bool
	UnionTypes  []string
	TypeField   string   // Name of the const field that identifies the type (e.g., "Type")
	TypeValue   string   // Const value for this type (e.g., "DATADOG")
	Implements  []string // List of union interfaces this type implements
}

// PackageData represents the complete package to generate
type PackageData struct {
	Package string
	Imports []string
	Models  []ModelStruct
}

func main() {
	config := parseFlags()

	log.Printf("🚀 Starting model generation from %s", config.SpecFile)

	// Parse OpenAPI specification
	spec, err := parseOpenAPISpec(config.SpecFile, config.PreviewSpec)
	if err != nil {
		log.Fatalf("Failed to parse OpenAPI spec: %v", err)
	}

	// Generate models from schemas
	models, err := generateModels(spec)
	if err != nil {
		log.Fatalf("Failed to generate models: %v", err)
	}

	// Create package data
	packageData := &PackageData{
		Package: config.PackageName,
		Imports: []string{"time"},
		Models:  models,
	}

	// Generate Go files
	if err := generateGoFiles(packageData, config.OutputDir); err != nil {
		log.Fatalf("Failed to generate Go files: %v", err)
	}

	log.Printf("✅ Successfully generated %d models in %s", len(models), config.OutputDir)
}

func parseFlags() *Config {
	config := &Config{}

	flag.StringVar(&config.SpecFile, "spec", "openapi.json", "Path to OpenAPI specification file")
	flag.StringVar(&config.PreviewSpec, "preview-spec", "", "Path to the OpenAPI specification file of the preview operations, none when empty")
	flag.StringVar(&config.OutputDir, "output", "models", "Output directory for generated models")
	flag.StringVar(&config.PackageName, "package", "models", "Go package name")
	flag.Parse()

	return config
}

// Schema is an alias for map[string]any used by openapi31
type Schema = map[string]any

// Helper functions to extract values from Schema (map[string]any)
func getSchemaType(schema Schema) []string {
	if t, ok := schema["type"].(string); ok {
		return []string{t}
	}
	if arr, ok := schema["type"].([]any); ok {
		result := make([]string, len(arr))
		for i, v := range arr {
			if s, ok := v.(string); ok {
				result[i] = s
			}
		}
		return result
	}
	return nil
}

func getSchemaTitle(schema Schema) string {
	if t, ok := schema["title"].(string); ok {
		return t
	}
	return ""
}

func getSchemaDescription(schema Schema) string {
	if d, ok := schema["description"].(string); ok {
		return d
	}
	return ""
}

func getSchemaRequired(schema Schema) []string {
	if arr, ok := schema["required"].([]any); ok {
		result := make([]string, len(arr))
		for i, v := range arr {
			if s, ok := v.(string); ok {
				result[i] = s
			}
		}
		return result
	}
	return nil
}

func getSchemaProperties(schema Schema) map[string]Schema {
	if props, ok := schema["properties"].(map[string]any); ok {
		result := make(map[string]Schema)
		for k, v := range props {
			if m, ok := v.(map[string]any); ok {
				result[k] = m
			}
		}
		return result
	}
	return nil
}

func getSchemaEnum(schema Schema) []string {
	if arr, ok := schema["enum"].([]any); ok {
		result := make([]string, len(arr))
		for i, v := range arr {
			if s, ok := v.(string); ok {
				result[i] = s
			} else {
				result[i] = fmt.Sprintf("%v", v)
			}
		}
		return result
	}
	return nil
}

func getSchemaItems(schema Schema) Schema {
	if items, ok := schema["items"].(map[string]any); ok {
		return items
	}
	return nil
}

func getSchemaFormat(schema Schema) string {
	if f, ok := schema["format"].(string); ok {
		return f
	}
	return ""
}

func getSchemaRef(schema Schema) string {
	if ref, ok := schema["$ref"].(string); ok {
		return ref
	}
	return ""
}

func getSchemaOneOf(schema Schema) []Schema {
	if arr, ok := schema["oneOf"].([]any); ok {
		result := make([]Schema, len(arr))
		for i, v := range arr {
			if m, ok := v.(map[string]any); ok {
				result[i] = m
			}
		}
		return result
	}
	return nil
}

func getSchemaAllOf(schema Schema) []Schema {
	if arr, ok := schema["allOf"].([]any); ok {
		result := make([]Schema, 0, len(arr))
		for _, v := range arr {
			if m, ok := v.(map[string]any); ok {
				result = append(result, m)
			}
		}
		return result
	}
	return nil
}

// allSchemas is every component schema of the document, for resolving the parts
// of an allOf.
var allSchemas map[string]Schema

// flattenAllOf turns an `allOf` composition into one object schema carrying the
// properties of every part, the way serde's `#[serde(flatten)]` lays them out
// on the wire — which is what the document describes with it:
// `UndrainedNode` is the fields of a `DrainOutcome` beside a node id and name,
// `TriggerCreateOpts` is a `TriggerConfig` and nothing else.
//
// A part that is a `$ref` contributes the referenced schema's properties; one
// that is itself an `allOf` contributes its parts'; one that is a `oneOf`
// contributes the properties of every variant, none of them required, since
// which variant is on the wire is only known at runtime. A property defined by
// two parts keeps the first definition. The composition's own `properties`,
// when it has any beside the `allOf`, count as one more part.
func flattenAllOf(schema Schema) Schema {
	merged := Schema{
		"type":       "object",
		"properties": map[string]any{},
	}
	if desc, ok := schema["description"]; ok {
		merged["description"] = desc
	}
	if title, ok := schema["title"]; ok {
		merged["title"] = title
	}
	required := []string{}
	seen := map[string]bool{}
	for _, part := range getSchemaAllOf(schema) {
		required = mergeSchemaPart(merged, part, false, required, seen)
	}
	if _, hasOwn := schema["properties"]; hasOwn {
		own := Schema{"properties": schema["properties"], "required": schema["required"]}
		required = mergeSchemaPart(merged, own, false, required, seen)
	}
	merged["required"] = required
	return merged
}

// mergeSchemaPart adds one part of a composition to merged and returns the
// required list extended with the part's own, unless optional.
func mergeSchemaPart(merged Schema, part Schema, optional bool, required []string, seen map[string]bool) []string {
	if ref := getSchemaRef(part); ref != "" {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if seen[name] {
			return required
		}
		seen[name] = true
		resolved, ok := allSchemas[name]
		if !ok {
			log.Printf("Warning: allOf part references undefined schema %s; its fields are left out", name)
			return required
		}
		return mergeSchemaPart(merged, resolved, optional, required, seen)
	}
	for _, sub := range getSchemaAllOf(part) {
		required = mergeSchemaPart(merged, sub, optional, required, seen)
	}
	for _, variant := range getSchemaOneOf(part) {
		required = mergeSchemaPart(merged, variant, true, required, seen)
	}
	properties := merged["properties"].(map[string]any)
	for propName, prop := range getSchemaProperties(part) {
		if _, exists := properties[propName]; !exists {
			properties[propName] = map[string]any(prop)
		}
	}
	if !optional {
		for _, name := range getSchemaRequired(part) {
			if !slices.Contains(required, name) {
				required = append(required, name)
			}
		}
	}
	return required
}

func getSchemaConst(schema Schema) (string, bool) {
	if c, ok := schema["const"].(string); ok {
		return c, true
	}
	return "", false
}

func getSchemaAdditionalProperties(schema Schema) (Schema, bool) {
	if ap, ok := schema["additionalProperties"]; ok {
		// Can be true (any type) or a schema object
		if apMap, ok := ap.(map[string]any); ok {
			return apMap, true
		}
		if apBool, ok := ap.(bool); ok && apBool {
			// additionalProperties: true means map[string]any
			return nil, true
		}
	}
	return nil, false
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

func generateModels(spec *openapi31.Spec) ([]ModelStruct, error) {
	var models []ModelStruct

	if spec.Components == nil || spec.Components.Schemas == nil {
		return models, nil
	}

	// Sort schema names alphabetically for consistent output
	var schemaNames []string
	for schemaName := range spec.Components.Schemas {
		schemaNames = append(schemaNames, schemaName)
	}
	sort.Strings(schemaNames)

	allSchemas = spec.Components.Schemas

	// Process each schema in components/schemas
	for _, schemaName := range schemaNames {
		schema := spec.Components.Schemas[schemaName]
		model, err := processSchema(schemaName, schema)
		if err != nil {
			log.Printf("Warning: Failed to process schema %s: %v", schemaName, err)
			continue
		}

		if model != nil {
			if preview.Marked(schema) {
				model.Preview = preview.TypeNotice
			}
			models = append(models, *model)
		}
	}

	// Sort models by name for consistent output
	sort.Slice(models, func(i, j int) bool {
		return models[i].Name < models[j].Name
	})

	// Build map of unions and their member types
	unionMembers := make(map[string][]string)
	for _, m := range models {
		if m.IsUnion {
			unionMembers[m.Name] = m.UnionTypes
		}
	}

	// Associate types with unions they implement.
	// Sort Implements at the end so generator output is deterministic — map
	// iteration order is randomized per Go run, which would otherwise reorder
	// To<Union>() methods in every regen.
	for i := range models {
		for unionName, members := range unionMembers {
			for _, member := range members {
				if models[i].Name == member {
					models[i].Implements = append(models[i].Implements, unionName)
				}
			}
		}
		sort.Strings(models[i].Implements)
	}

	return models, nil
}

func processSchema(name string, schema Schema) (*ModelStruct, error) {
	// Handle enum types
	if len(getSchemaEnum(schema)) > 0 {
		return processEnumSchema(name, schema)
	}

	// Handle oneOf union types
	if len(getSchemaOneOf(schema)) > 0 {
		return processOneOfSchema(name, schema)
	}

	// Handle allOf compositions: one object carrying the fields of every part.
	if getSchemaAllOf(schema) != nil {
		return processObjectSchema(name, flattenAllOf(schema))
	}

	// Handle object types
	schemaTypes := getSchemaType(schema)
	if len(schemaTypes) > 0 && schemaTypes[0] == "object" {
		// Check if this is a map type (object with additionalProperties)
		if apSchema, hasAP := getSchemaAdditionalProperties(schema); hasAP {
			// Check if there are also regular properties
			properties := getSchemaProperties(schema)
			if len(properties) == 0 {
				// Pure map type (no fixed properties, only additionalProperties)
				return processMapSchema(name, schema, apSchema)
			}
			// Mixed object with both properties and additionalProperties
			// Treat as regular object for now
		}
		return processObjectSchema(name, schema)
	}

	// Handle named scalar types (type aliases).
	//
	// A `title` used to be required here, which silently dropped every scalar component that
	// documents itself with `description` instead (`SemanticTag`,
	// `Gpus`, `ScalingFactor`, …). They are named components and other schemas `$ref` them, so
	// emitting nothing left the package referring to types that did not exist. Being a named
	// component is what makes the alias necessary; the title never was.
	if len(schemaTypes) > 0 {
		return processTypeAliasSchema(name, schema)
	}

	// Handle empty schemas (schemas with only a title and no properties or type)
	// This happens when a schema is referenced but not fully defined in the OpenAPI spec
	if getSchemaTitle(schema) != "" && len(getSchemaProperties(schema)) == 0 {
		log.Printf("Warning: Schema %s has only a title and no type definition - using 'any'", name)
		model := &ModelStruct{
			Name:        toGoStructName(name),
			Comment:     formatComment(getSchemaDescription(schema)),
			IsTypeAlias: true,
			AliasType:   "any",
		}
		return model, nil
	}

	// Skip other schemas
	return nil, nil
}

func processMapSchema(name string, schema Schema, additionalPropertiesSchema Schema) (*ModelStruct, error) {
	var valueType string

	if additionalPropertiesSchema == nil {
		// additionalProperties: true means map[string]any
		valueType = "any"
	} else {
		// Get the type of the values
		vt, _, err := getGoType(additionalPropertiesSchema, true)
		if err != nil {
			return nil, err
		}
		valueType = vt
	}

	// Create a type alias for the map
	mapType := fmt.Sprintf("map[string]%s", valueType)
	model := &ModelStruct{
		Name:        toGoStructName(name),
		Comment:     formatComment(getSchemaDescription(schema)),
		IsTypeAlias: true,
		AliasType:   mapType,
	}

	return model, nil
}

func processEnumSchema(name string, schema Schema) (*ModelStruct, error) {
	// Determine the enum's base type from the schema
	enumType := "string" // Default to string
	schemaTypes := getSchemaType(schema)
	if len(schemaTypes) > 0 {
		switch schemaTypes[0] {
		case "integer":
			enumType = "int"
		case "number":
			enumType = "float64"
		case "boolean":
			enumType = "bool"
		case "string":
			enumType = "string"
		}
	}

	model := &ModelStruct{
		Name:       toGoStructName(name),
		Comment:    formatComment(getSchemaDescription(schema)),
		IsEnum:     true,
		EnumType:   enumType,
		EnumValues: getSchemaEnum(schema),
	}

	return model, nil
}

func processTypeAliasSchema(name string, schema Schema) (*ModelStruct, error) {
	// For type aliases, we need to get the underlying primitive type
	// not the title, so we create a copy without the title
	schemaForType := make(Schema)
	maps.Copy(schemaForType, schema)
	delete(schemaForType, "title")

	// Get the underlying Go type
	goType, _, err := getGoType(schemaForType, true)
	if err != nil {
		return nil, err
	}

	// Create a type alias
	model := &ModelStruct{
		Name:        toGoStructName(name),
		Comment:     formatComment(getSchemaDescription(schema)),
		IsTypeAlias: true,
		AliasType:   goType,
	}

	return model, nil
}

func processOneOfSchema(name string, schema Schema) (*ModelStruct, error) {
	// For oneOf, we'll create an interface type in Go
	var unionTypes []string

	for _, oneOfSchema := range getSchemaOneOf(schema) {
		if ref := getSchemaRef(oneOfSchema); ref != "" {
			// Extract type name from $ref
			refName := strings.TrimPrefix(ref, "#/components/schemas/")
			unionTypes = append(unionTypes, toGoStructName(refName))
		} else if len(getSchemaType(oneOfSchema)) > 0 {
			// Get the Go type for primitive types
			goType, _, err := getGoType(oneOfSchema, true)
			if err != nil {
				return nil, err
			}
			unionTypes = append(unionTypes, goType)
		}
	}

	model := &ModelStruct{
		Name:       toGoStructName(name),
		Comment:    formatComment(getSchemaDescription(schema)),
		IsUnion:    true,
		UnionTypes: unionTypes,
	}

	return model, nil
}

func processObjectSchema(name string, schema Schema) (*ModelStruct, error) {
	model := &ModelStruct{
		Name:    toGoStructName(name),
		Comment: formatComment(getSchemaDescription(schema)),
		Fields:  make([]ModelField, 0),
	}

	// Get required fields
	requiredFields := make(map[string]bool)
	for _, req := range getSchemaRequired(schema) {
		requiredFields[req] = true
	}

	// Sort property names alphabetically for consistent output
	properties := getSchemaProperties(schema)
	var propNames []string
	for propName := range properties {
		propNames = append(propNames, propName)
	}
	sort.Strings(propNames)

	// Process properties
	for _, propName := range propNames {
		propSchema := properties[propName]
		field, err := processProperty(propName, propSchema, requiredFields[propName])
		if err != nil {
			log.Printf("Warning: Failed to process property %s.%s: %v", name, propName, err)
			continue
		}

		// If this field has a const value, track it
		if field.ConstValue != "" {
			model.TypeField = field.Name
			model.TypeValue = field.ConstValue
		}

		model.Fields = append(model.Fields, *field)
	}

	// Sort fields by name for consistent output
	sort.Slice(model.Fields, func(i, j int) bool {
		return model.Fields[i].Name < model.Fields[j].Name
	})

	return model, nil
}

func processProperty(propName string, propSchema Schema, isRequired bool) (*ModelField, error) {
	description := getSchemaDescription(propSchema)
	notice := ""
	if deprecated, _ := propSchema["deprecated"].(bool); deprecated {
		description, notice = deprecation.Split(description)
	}

	field := &ModelField{
		Name:       toGoFieldName(propName),
		Comment:    formatComment(description),
		Deprecated: notice,
		IsRequired: isRequired,
	}

	// Check for const value
	if constVal, hasConst := getSchemaConst(propSchema); hasConst {
		field.ConstValue = constVal
	}

	// Determine Go type
	goType, isPointer, err := getGoType(propSchema, isRequired)
	if err != nil {
		return nil, err
	}

	field.Type = goType
	field.JSONTag = buildJSONTag(propName, goType, isRequired)
	// Slices and maps carry their own nil, so a pointer adds a dereference before
	// every len, range and index and expresses nothing extra. `*map[string]any` is
	// what the Terraform provider could neither range over nor index.
	field.IsPointer = isPointer &&
		!strings.HasPrefix(goType, "[]") &&
		!strings.HasPrefix(goType, "map[")

	return field, nil
}

// unwrapNullable returns the meaningful half of OpenAPI 3.1's nullable idiom,
// `oneOf: [{"type": "null"}, X]`, and whether the schema was of that shape.
//
// 3.0 spelled a nullable property `$ref` plus `nullable: true`; 3.1 has no
// `nullable` keyword and unions with the null type instead. Without this, such a
// property carries neither `$ref` nor `type`, so getGoType fell through to `any`
// and every nullable reference in the document lost its type — 109 fields across
// 70 models, where the previous document produced none.
func unwrapNullable(schema Schema) (Schema, bool) {
	members := getSchemaOneOf(schema)
	if len(members) != 2 {
		return nil, false
	}
	var inner Schema
	var sawNull bool
	for _, member := range members {
		types := getSchemaType(member)
		if len(types) == 1 && types[0] == "null" {
			sawNull = true
			continue
		}
		inner = member
	}
	if !sawNull || inner == nil {
		return nil, false
	}
	return inner, true
}

func getGoType(schema Schema, isRequired bool) (string, bool, error) {
	// A nullable reference is the referenced type, behind a pointer — except for
	// slices and maps, which carry their own nil and would otherwise become the
	// unusable `*map[string]any`.
	if inner, ok := unwrapNullable(schema); ok {
		goType, isPointer, err := getGoType(inner, false)
		if strings.HasPrefix(goType, "[]") || strings.HasPrefix(goType, "map[") {
			isPointer = false
		}
		return goType, isPointer, err
	}

	// Handle $ref types
	if ref := getSchemaRef(schema); ref != "" {
		refName := strings.TrimPrefix(ref, "#/components/schemas/")
		return toGoStructName(refName), !isRequired, nil
	}

	schemaTypes := getSchemaType(schema)
	if len(schemaTypes) == 0 {
		// Check title for enum references
		if title := getSchemaTitle(schema); title != "" {
			return toGoStructName(title), !isRequired, nil
		}
		return "any", !isRequired, nil
	}

	schemaType := schemaTypes[0]
	isPointer := !isRequired

	switch schemaType {
	case "string":
		if getSchemaFormat(schema) == "date-time" {
			return "time.Time", isPointer, nil
		}
		// Check if this is an enum reference
		if title := getSchemaTitle(schema); title != "" {
			return toGoStructName(title), isPointer, nil
		}
		return "string", isPointer, nil

	case "integer":
		return "int", isPointer, nil

	case "number":
		return "float64", isPointer, nil

	case "boolean":
		return "bool", isPointer, nil

	case "array":
		if items := getSchemaItems(schema); items != nil {
			itemType, _, err := getGoType(items, true)
			if err != nil {
				return "", false, err
			}
			// For slices, never use pointer even if optional - empty slice is the zero value
			return "[]" + itemType, false, nil
		}
		// For slices, never use pointer even if optional - empty slice is the zero value
		return "[]any", false, nil

	case "object":
		// An inline object with typed additionalProperties is a map of that type
		// (`envVars: {additionalProperties: {type: string}}` is `map[string]string`); with
		// untyped ones, or with none, a map of anything. Maps carry their own nil, so never a
		// pointer.
		if apSchema, hasAP := getSchemaAdditionalProperties(schema); hasAP && apSchema != nil {
			valueType, _, err := getGoType(apSchema, true)
			if err != nil {
				return "", false, err
			}
			return "map[string]" + valueType, false, nil
		}
		return "map[string]any", false, nil

	default:
		return "any", isPointer, nil
	}
}

func buildJSONTag(propName, goType string, isRequired bool) string {
	if isRequired {
		return fmt.Sprintf("`json:\"%s\"`", propName)
	}
	return fmt.Sprintf("`json:\"%s\"`", gotype.OptionalTag(propName, goType))
}

func toGoStructName(name string) string {
	// Preserve exact casing for certain names to avoid conflicts
	if name == "WireGuard" {
		return "WireGuard"
	}
	return toPascalCase(name)
}

func toGoFieldName(name string) string {
	// Handle special cases for better Go naming
	switch strings.ToLower(name) {
	case "id":
		return "ID"
	case "url":
		return "URL"
	case "uri":
		return "URI"
	case "api":
		return "API"
	case "ttl":
		return "TTL"
	}

	// Convert snake_case and kebab-case to PascalCase
	result := toPascalCase(name)

	// Fix common Go naming conventions for ID suffixes
	result = fixIdSuffixes(result)

	return result
}

func fixIdSuffixes(s string) string {
	// Fix common Go naming conventions for ID-related suffixes
	// This ensures clusterId becomes ClusterID, ownerId becomes OwnerID, etc.
	replacements := map[string]string{
		"Id":    "ID",
		"Dns":   "DNS",
		"Ip":    "IP",
		"Ipam":  "IPAM",
		"Url":   "URL",
		"Uri":   "URI",
		"Api":   "API",
		"Tls":   "TLS",
		"Ttl":   "TTL",
		"Sql":   "SQL",
		"Http":  "HTTP",
		"Https": "HTTPS",
		"Json":  "JSON",
		"Xml":   "XML",
		"Uuid":  "UUID",
	}

	for old, new := range replacements {
		// Replace at the end of the string (suffix)
		if strings.HasSuffix(s, old) {
			s = strings.TrimSuffix(s, old) + new
			continue
		}

		// Replace in the middle when followed by another capital letter (A-Z)
		for i := 'A'; i <= 'Z'; i++ {
			next := string(i)
			s = strings.ReplaceAll(s, old+next, new+next)
		}
	}

	return s
}

func toPascalCase(s string) string {
	// Handle special cases and clean input
	s = strings.ReplaceAll(s, ".", "_DOT_")
	s = strings.ReplaceAll(s, "+", "_PLUS_")
	s = strings.ReplaceAll(s, "*", "_STAR_")
	s = strings.ReplaceAll(s, "/", "_SLASH_")

	// Check if string contains separators (underscore, hyphen, space)
	hasSeparators := strings.ContainsAny(s, "_- ")

	if !hasSeparators {
		// No separators - preserve original casing (already PascalCase or camelCase)
		// Just ensure first letter is uppercase, keep rest as-is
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

func formatComment(description string) string {
	if description == "" {
		return ""
	}

	// Clean up the description
	desc := strings.TrimSpace(description)
	desc = strings.ReplaceAll(desc, "\n", " ")

	// Limit length, counting runes rather than bytes.
	//
	// Slicing a Go string by byte offset cuts a multi-byte character in half, and the result is
	// not valid UTF-8 — `gofmt` then refuses the file and the model is silently dropped. Latent
	// while descriptions were ASCII; the document's descriptions use em-dashes and accented
	// text, so `WannabeToken` disappeared this way.
	if runes := []rune(desc); len(runes) > 100 {
		desc = string(runes[:97]) + "..."
	}

	return desc
}

func generateFileName(typeName, suffix string) string {
	// Convert to snake_case to avoid file name conflicts with case-insensitive file systems
	// but preserve unique identifiers
	return toSnakeCase(typeName) + suffix
}

func toSnakeCase(s string) string {
	var result strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			result.WriteByte('_')
		}
		result.WriteRune(r)
	}
	return strings.ToLower(result.String())
}

func generateGoFiles(packageData *PackageData, outputDir string) error {
	// Ensure output directory exists
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	// Generate individual files for each model
	enumCount := 0
	structCount := 0
	aliasCount := 0

	// Emit shared helpers used by generated files (e.g. peekType used by tagged
	// unions). Written once, regenerated on every run so it survives clean.
	if err := generateJSONHelpersFile(packageData, outputDir); err != nil {
		log.Printf("Warning: Failed to generate helpers file: %v", err)
	}

	for _, model := range packageData.Models {
		if model.IsEnum {
			if err := generateSingleEnumFile(model, packageData, outputDir); err != nil {
				log.Printf("Warning: Failed to generate enum file for %s: %v", model.Name, err)
				continue
			}
			enumCount++
		} else if model.IsTypeAlias {
			if err := generateSingleTypeAliasFile(model, packageData, outputDir); err != nil {
				log.Printf("Warning: Failed to generate type alias file for %s: %v", model.Name, err)
				continue
			}
			aliasCount++
		} else if model.IsUnion {
			if err := generateSingleUnionFile(model, packageData, outputDir); err != nil {
				log.Printf("Warning: Failed to generate union file for %s: %v", model.Name, err)
				continue
			}
			aliasCount++ // Count unions as aliases for simplicity
		} else {
			if err := generateSingleStructFile(model, packageData, outputDir); err != nil {
				log.Printf("Warning: Failed to generate struct file for %s: %v", model.Name, err)
				continue
			}
			structCount++
		}
	}

	log.Printf("📊 Generated %d enum files, %d struct files, and %d type alias files", enumCount, structCount, aliasCount)
	return nil
}

// generateJSONHelpersFile emits a small set of stdlib-only JSON helpers that
// generated tagged-union files rely on. Kept in a single fixed file so it
// survives `make clean` and stays trivially auditable.
func generateJSONHelpersFile(packageData *PackageData, outputDir string) error {
	f := NewFile(packageData.Package)
	f.HeaderComment("Code generated by generate-models. DO NOT EDIT.")

	f.Comment("peekType extracts the OpenAPI discriminator (\"type\" field) from a JSON")
	f.Comment("object without fully decoding the payload. The stdlib decoder skips")
	f.Comment("unrelated keys at parse time, so this is the lightest stdlib-only way")
	f.Comment("to inspect a single field.")
	f.Comment("")
	f.Comment("Empty/nil/\"null\" inputs return (\"\", nil) so callers don't have to guard")
	f.Comment("against them. Anything else that fails to parse as a JSON object returns")
	f.Comment("the underlying decode error.")
	f.Func().Id("peekType").Params(Id("data").Index().Byte()).Params(String(), Error()).Block(
		If(Len(Id("data")).Op("==").Lit(0).Op("||").String().Parens(Id("data")).Op("==").Lit("null")).Block(
			Return(Lit(""), Nil()),
		),
		Var().Id("t").Struct(
			Id("Type").String().Tag(map[string]string{"json": "type"}),
		),
		If(Err().Op(":=").Qual("encoding/json", "Unmarshal").Call(Id("data"), Op("&").Id("t")), Err().Op("!=").Nil()).Block(
			Return(Lit(""), Err()),
		),
		Return(Id("t").Dot("Type"), Nil()),
	)
	f.Line()

	// formatVerbSpec rebuilds the original fmt verb string (with flags, width,
	// precision) from a fmt.State + verb. Used by tagged-union Format methods
	// to propagate the user's verb to the concrete type.
	f.Comment("formatVerbSpec rebuilds the original verb string (e.g. \"%+v\", \"%#v\", \"%s\")")
	f.Comment("from a fmt.State + verb so a Format method can pass it through to a")
	f.Comment("delegated value via fmt.Fprintf.")
	f.Func().Id("formatVerbSpec").Params(Id("f").Qual("fmt", "State"), Id("verb").Rune()).String().Block(
		Var().Id("b").Qual("strings", "Builder"),
		Id("b").Dot("WriteByte").Call(LitRune('%')),
		For(List(Id("_"), Id("flag")).Op(":=").Range().Index(Op("...")).Rune().Values(LitRune('+'), LitRune('-'), LitRune('#'), LitRune(' '), LitRune('0'))).Block(
			If(Id("f").Dot("Flag").Call(Int().Parens(Id("flag")))).Block(
				Id("b").Dot("WriteRune").Call(Id("flag")),
			),
		),
		If(List(Id("w"), Id("ok")).Op(":=").Id("f").Dot("Width").Call(), Id("ok")).Block(
			Qual("fmt", "Fprintf").Call(Op("&").Id("b"), Lit("%d"), Id("w")),
		),
		If(List(Id("p"), Id("ok")).Op(":=").Id("f").Dot("Precision").Call(), Id("ok")).Block(
			Qual("fmt", "Fprintf").Call(Op("&").Id("b"), Lit(".%d"), Id("p")),
		),
		Id("b").Dot("WriteRune").Call(Id("verb")),
		Return(Id("b").Dot("String").Call()),
	)

	outputFile := filepath.Join(outputDir, "json_helpers.go")
	return f.Save(outputFile)
}

// commentPreview closes the doc comment of a type only preview operations use
// with a paragraph saying so. It is called right after the comment of the type,
// before its declaration.
func commentPreview(f *File, model ModelStruct) {
	if model.Preview == "" {
		return
	}
	f.Comment("")
	f.Comment(model.Preview)
}

func generateSingleEnumFile(enum ModelStruct, packageData *PackageData, outputDir string) error {
	f := NewFile(packageData.Package)
	f.HeaderComment("Code generated by generate-models. DO NOT EDIT.")

	// Type declaration
	f.Comment(fmt.Sprintf("%s represents %s", enum.Name, enum.Comment))
	commentPreview(f, enum)
	f.Type().Id(enum.Name).Id(enum.EnumType)

	// Const block
	var defs []Code
	for _, value := range enum.EnumValues {
		defs = append(defs, Id(enum.Name+toPascalCase(value)).Id(enum.Name).Op("=").Lit(value))
	}
	f.Const().Defs(defs...)
	f.Line()

	// Generate method to convert to native type
	methodName, returnType := getEnumMethodName(enum.EnumType)
	f.Comment(fmt.Sprintf("%s returns the underlying %s value", methodName, enum.EnumType))
	f.Func().Params(Id("e").Id(enum.Name)).Id(methodName).Params().Id(returnType).Block(
		Return(Id(returnType).Parens(Id("e"))),
	)

	// Write to individual file
	fileName := generateFileName(enum.Name, "_enum.go")
	outputFile := filepath.Join(outputDir, fileName)
	return f.Save(outputFile)
}

// getEnumMethodName returns the method name and return type for an enum's native type conversion
func getEnumMethodName(enumType string) (methodName string, returnType string) {
	switch enumType {
	case "string":
		return "String", "string"
	case "int":
		return "Int", "int"
	case "int32":
		return "Int32", "int32"
	case "int64":
		return "Int64", "int64"
	case "float32":
		return "Float32", "float32"
	case "float64":
		return "Float64", "float64"
	case "bool":
		return "Bool", "bool"
	default:
		// Default to String for unknown types
		return "String", enumType
	}
}

func generateSingleTypeAliasFile(alias ModelStruct, packageData *PackageData, outputDir string) error {
	// Special handling for 'any' aliases: check if a non-alias file already exists
	if alias.AliasType == "any" {
		// Check if there's already a struct file for this type (without _alias suffix)
		structFileName := generateFileName(alias.Name, ".go")
		structFile := filepath.Join(outputDir, structFileName)
		if _, err := os.Stat(structFile); err == nil {
			// File exists - skip generating the 'any' alias to avoid overwriting
			log.Printf("Skipping 'any' alias for %s - struct file already exists at %s", alias.Name, structFileName)
			return nil
		}
	}

	f := NewFile(packageData.Package)
	f.HeaderComment("Code generated by generate-models. DO NOT EDIT.")

	// Type declaration with comment
	f.Comment(fmt.Sprintf("%s %s", alias.Name, alias.Comment))
	commentPreview(f, alias)
	f.Type().Id(alias.Name).Op("=").Add(parseTypeCode(alias.AliasType))

	// Write to individual file
	fileName := generateFileName(alias.Name, "_alias.go")
	outputFile := filepath.Join(outputDir, fileName)
	return f.Save(outputFile)
}

// generateSingleUnionFile emits a tagged-union struct rather than a Go
// interface. The struct stores the raw JSON payload plus the discriminator
// value, exposes Type() and As<Member>()/From<Member>() helpers, and
// implements json.Marshaler/Unmarshaler so that it round-trips transparently
// when used as a field of another struct (no parent UnmarshalJSON needed).
//
// Why a struct, not an interface?
//   - Slices/fields of <Union> decode/encode without any custom logic on the
//     parent.
//   - No name-collision footguns when generating dispatchers.
//   - Round-trip is byte-for-byte (we re-emit the bytes we received).
func generateSingleUnionFile(union ModelStruct, packageData *PackageData, outputDir string) error {
	f := NewFile(packageData.Package)
	f.HeaderComment("Code generated by generate-models. DO NOT EDIT.")

	f.Comment(fmt.Sprintf("%s %s", union.Name, union.Comment))
	f.Comment(fmt.Sprintf("Tagged union - can hold one of: %s", strings.Join(union.UnionTypes, ", ")))
	commentPreview(f, union)

	// type <Union> struct { raw json.RawMessage }
	// The discriminator is not cached — Type() peeks it from raw on demand.
	// Single source of truth, can't desync with the payload.
	f.Type().Id(union.Name).Struct(
		Id("raw").Qual("encoding/json", "RawMessage"),
	)
	f.Line()

	// Type() reads the discriminator straight from raw via peekType.
	f.Comment("Type returns the OpenAPI discriminator (\"type\" field) of the held value.")
	f.Comment("Returns \"\" when empty or when the payload is not a JSON object with a \"type\" key.")
	f.Func().Params(Id("u").Id(union.Name)).Id("Type").Params().String().Block(
		List(Id("t"), Id("_")).Op(":=").Id("peekType").Call(Id("u").Dot("raw")),
		Return(Id("t")),
	)
	f.Line()

	// MarshalJSON returns the raw bytes (or "null" when empty).
	f.Comment("MarshalJSON returns the raw JSON payload of the held value, or null if empty.")
	f.Func().Params(Id("u").Id(union.Name)).Id("MarshalJSON").Params().Params(Index().Byte(), Error()).Block(
		If(Id("u").Dot("raw").Op("==").Nil()).Block(
			Return(Index().Byte().Parens(Lit("null")), Nil()),
		),
		Return(Id("u").Dot("raw"), Nil()),
	)
	f.Line()

	// UnmarshalJSON just stores the bytes — discriminator is read lazily.
	// "null" / empty inputs are stored verbatim; Type()/As<Member>() handle
	// them via peekType which returns "" for those cases.
	f.Comment("UnmarshalJSON stores the raw payload. Use Type() to inspect the discriminator")
	f.Comment("or As<Member>() to materialize a concrete value.")
	f.Func().Params(Id("u").Op("*").Id(union.Name)).Id("UnmarshalJSON").Params(Id("data").Index().Byte()).Error().Block(
		Id("u").Dot("raw").Op("=").Append(Id("u").Dot("raw").Index(Op(":").Lit(0)), Id("data").Op("...")),
		Return(Nil()),
	)
	f.Line()

	// Decode is the way into a union whose members carry no discriminator:
	// such a union gets no As<Member>() below, and the caller knows from the
	// operation which member to expect.
	f.Comment("Decode decodes the held payload into v, a pointer to the member the caller expects.")
	f.Comment("It is the only typed access to a union whose members carry no discriminator.")
	f.Func().Params(Id("u").Id(union.Name)).Id("Decode").Params(Id("v").Any()).Error().Block(
		Return(Qual("encoding/json", "Unmarshal").Call(Id("u").Dot("raw"), Id("v"))),
	)
	f.Line()

	dispatchable := unionDispatchableMembers(union, packageData.Models)

	// Format implements fmt.Formatter so that fmt verbs (%v, %+v, %#v, %s, …)
	// dispatch to the concrete variant rather than printing the raw byte slice.
	// Unknown variants fall back to the raw JSON bytes.
	if len(dispatchable) > 0 {
		emitUnionFormat(f, union, dispatchable)
	}

	// <Union>Variant interface: anything that can be wrapped into the union.
	// Each member's To<Union>() method satisfies this interface, so users can
	// write generic helpers that accept any variant.
	if len(dispatchable) > 0 {
		variantName := union.Name + "Variant"
		f.Comment(fmt.Sprintf("%s is satisfied by every concrete type that can be wrapped into a %s.", variantName, union.Name))
		f.Comment("Lets generic code accept any variant without naming each one.")
		f.Type().Id(variantName).Interface(
			Id("To" + union.Name).Params().Id(union.Name),
		)
		f.Line()
	}

	// One As<Member>() / NewFrom<Member>() pair per dispatchable member.
	for _, m := range dispatchable {
		emitUnionAccessors(f, union, m)
	}

	fileName := generateFileName(union.Name, "_union.go")
	outputFile := filepath.Join(outputDir, fileName)
	return f.Save(outputFile)
}

// unionDispatchableMembers returns members carrying a discriminator const we
// can switch on. Members whose Go name collides with another schema are
// skipped: the const may or may not survive the file overwrite, so we don't
// want generated code referencing it.
func unionDispatchableMembers(union ModelStruct, models []ModelStruct) []ModelStruct {
	nameCount := make(map[string]int, len(models))
	for _, m := range models {
		nameCount[m.Name]++
	}

	out := make([]ModelStruct, 0, len(union.UnionTypes))
	for _, memberName := range union.UnionTypes {
		if nameCount[memberName] > 1 {
			continue
		}
		for _, m := range models {
			if m.Name == memberName && m.TypeField != "" && m.TypeValue != "" {
				out = append(out, m)
				break
			}
		}
	}
	return out
}

// emitUnionAccessors writes:
//
//	func (u <Union>) As<Member>() (<Member>, bool)
//	func New<Union>From<Member>(v <Member>) (<Union>, error)
func emitUnionAccessors(f *File, union ModelStruct, member ModelStruct) {
	constName := member.Name + member.TypeField

	// As<Member>() (<Member>, bool).
	// peekType handles a nil/empty/"null" raw by returning ("", nil), which
	// then falls through the discriminator check naturally — no explicit
	// nil guard needed.
	asName := "As" + member.Name
	f.Comment(fmt.Sprintf("%s decodes the held payload as a %s. The bool is false if the union", asName, member.Name))
	f.Comment("does not currently hold this variant or the payload fails to decode.")
	f.Func().Params(Id("u").Id(union.Name)).Id(asName).Params().Params(Id(member.Name), Bool()).Block(
		Var().Id("v").Id(member.Name),
		If(List(Id("t"), Err()).Op(":=").Id("peekType").Call(Id("u").Dot("raw")),
			Err().Op("!=").Nil().Op("||").Id("t").Op("!=").Id(constName)).Block(
			Return(Id("v"), False()),
		),
		If(Err().Op(":=").Qual("encoding/json", "Unmarshal").Call(Id("u").Dot("raw"), Op("&").Id("v")), Err().Op("!=").Nil()).Block(
			Return(Id("v"), False()),
		),
		Return(Id("v"), True()),
	)
	f.Line()

	// New<Union>From<Member>(<Member>) (<Union>, error)
	// The discriminator is set automatically by <Member>'s MarshalJSON; this
	// constructor exists for parity with idiomatic Go "NewX" naming.
	newName := "New" + union.Name + "From" + member.Name
	f.Comment(fmt.Sprintf("%s wraps a %s into a %s ready to be JSON-encoded.", newName, member.Name, union.Name))
	f.Func().Id(newName).Params(Id("v").Id(member.Name)).Params(Id(union.Name), Error()).Block(
		List(Id("raw"), Err()).Op(":=").Qual("encoding/json", "Marshal").Call(Id("v")),
		If(Err().Op("!=").Nil()).Block(
			Return(Id(union.Name).Values(), Err()),
		),
		Return(Id(union.Name).Values(Dict{Id("raw"): Id("raw")}), Nil()),
	)
	f.Line()
}

// emitUnionFormat writes a fmt.Formatter implementation that dispatches each
// known variant to its concrete type. The user's verb (with flags, width,
// precision) is propagated via formatVerbSpec so %+v, %#v etc. behave the
// same as if the concrete value had been printed directly.
//
// Unknown variants fall back to writing the raw JSON bytes — better than
// nothing for forward-compat with future server-side variants.
func emitUnionFormat(f *File, union ModelStruct, members []ModelStruct) {
	cases := make([]Code, 0, len(members)+1)
	for _, m := range members {
		constName := m.Name + m.TypeField
		cases = append(cases, Case(Id(constName)).Block(
			List(Id("v"), Id("_")).Op(":=").Id("u").Dot("As"+m.Name).Call(),
			Qual("fmt", "Fprintf").Call(Id("f"), Id("formatVerbSpec").Call(Id("f"), Id("verb")), Id("v")),
		))
	}
	cases = append(cases, Default().Block(
		// Unknown variant or empty raw → write the raw payload (or "null").
		If(Id("u").Dot("raw").Op("==").Nil()).Block(
			Id("f").Dot("Write").Call(Index().Byte().Parens(Lit("null"))),
			Return(),
		),
		Id("f").Dot("Write").Call(Id("u").Dot("raw")),
	))

	f.Comment("Format implements fmt.Formatter: dispatches the verb to the concrete")
	f.Comment("variant currently held, falling back to the raw JSON bytes for unknown")
	f.Comment("or empty values. Lets %+v on a parent struct render this field as the")
	f.Comment("matching concrete type instead of a byte slice.")
	f.Func().Params(Id("u").Id(union.Name)).Id("Format").Params(Id("f").Qual("fmt", "State"), Id("verb").Rune()).Block(
		Switch(Id("u").Dot("Type").Call()).Block(cases...),
	)
	f.Line()
}

func generateSingleStructFile(model ModelStruct, packageData *PackageData, outputDir string) error {
	f := NewFile(packageData.Package)
	f.HeaderComment("Code generated by generate-models. DO NOT EDIT.")

	// Generate const for the type value if present
	if model.TypeValue != "" && model.TypeField != "" {
		constName := model.Name + model.TypeField
		f.Const().Id(constName).Op("=").Lit(model.TypeValue)
		f.Line()
	}

	// Struct comment
	f.Comment(fmt.Sprintf("%s %s", model.Name, model.Comment))
	commentPreview(f, model)

	// Build struct fields
	var fields []Code
	for _, field := range model.Fields {
		fieldCode := Id(field.Name)
		if field.IsPointer {
			fieldCode = fieldCode.Op("*")
		}
		fieldCode = fieldCode.Add(parseTypeCode(field.Type))

		// Parse JSON tag
		if field.JSONTag != "" {
			// Extract the tag value from `json:"..."` format
			tagValue := strings.TrimPrefix(field.JSONTag, "`json:\"")
			tagValue = strings.TrimSuffix(tagValue, "\"`")
			fieldCode = fieldCode.Tag(map[string]string{"json": tagValue})
		}

		// A deprecation notice is read from the doc comment, above the field, never from a
		// trailing one: the description moves there with it.
		if field.Deprecated != "" {
			if field.Comment != "" {
				fields = append(fields, Comment(field.Comment), Comment(""))
			}
			fields = append(fields, Comment(field.Deprecated), fieldCode)
			continue
		}

		if field.Comment != "" {
			fieldCode = fieldCode.Comment(field.Comment)
		}
		fields = append(fields, fieldCode)
	}

	f.Type().Id(model.Name).Struct(fields...)
	f.Line()

	// Generate GetType() method if this struct has a type const
	if model.TypeValue != "" && model.TypeField != "" {
		constName := model.Name + model.TypeField
		f.Comment(fmt.Sprintf("GetType returns the type identifier for %s", model.Name))
		f.Func().Params(Id("r").Id(model.Name)).Id("GetType").Params().String().Block(
			Return(Id(constName)),
		)
		f.Line()

		// MarshalJSON forces the discriminator field to the const before
		// encoding. Means callers can `json.Marshal(cp)` directly without
		// remembering to set cp.Type — the wire format is always valid.
		//
		// Uses the alias trick: `type alias <Name>` (no `=`) creates a new
		// type that drops the method set, so the standard encoder handles
		// fields normally without recursing back into MarshalJSON.
		const aliasName = "alias"
		f.Comment("MarshalJSON forces the discriminator field to the constant value before")
		f.Comment(fmt.Sprintf("encoding so that json.Marshal(%s{...}) always produces a valid", model.Name))
		f.Comment("payload — no need to set the type field manually.")
		f.Func().Params(Id("v").Id(model.Name)).Id("MarshalJSON").Params().Params(Index().Byte(), Error()).Block(
			Id("v").Dot(model.TypeField).Op("=").Id(constName),
			Type().Id(aliasName).Id(model.Name),
			Return(Qual("encoding/json", "Marshal").Call(Parens(Id(aliasName)).Parens(Id("v")))),
		)
		f.Line()
	}

	// For each union this struct implements (and where it's a dispatchable
	// member), emit a To<Union>() method that wraps it. Mirrors the free
	// function New<Union>From<Member> but reads more naturally:
	//
	//   ng.Peers = append(ng.Peers, CleverPeer{...}.ToPeer())
	if model.TypeField != "" && model.TypeValue != "" {
		emitToUnionMethods(f, model, packageData.Models)
	}

	// Write to individual file
	fileName := generateFileName(model.Name, ".go")
	outputFile := filepath.Join(outputDir, fileName)
	return f.Save(outputFile)
}

// emitToUnionMethods generates a To<Union>() method on `model` for each
// dispatchable union it implements. Skipped when the member can't be safely
// referenced (no discriminator const, or name collision in the spec).
func emitToUnionMethods(f *File, model ModelStruct, models []ModelStruct) {
	for _, unionName := range model.Implements {
		// Find the union definition.
		var union *ModelStruct
		for i := range models {
			if models[i].Name == unionName && models[i].IsUnion {
				union = &models[i]
				break
			}
		}
		if union == nil {
			continue
		}
		// Confirm this member is dispatchable for this union.
		isDispatchable := false
		for _, dm := range unionDispatchableMembers(*union, models) {
			if dm.Name == model.Name {
				isDispatchable = true
				break
			}
		}
		if !isDispatchable {
			continue
		}

		methodName := "To" + unionName
		f.Comment(fmt.Sprintf("%s wraps the value into a %s ready to be JSON-encoded.", methodName, unionName))
		f.Comment(fmt.Sprintf("The discriminator is set automatically by %s's MarshalJSON.", model.Name))
		f.Func().Params(Id("v").Id(model.Name)).Id(methodName).Params().Id(unionName).Block(
			// json.Marshal goes through our custom MarshalJSON which sets
			// the discriminator. Cannot fail in practice for generated
			// structs (no func/chan fields).
			List(Id("raw"), Id("_")).Op(":=").Qual("encoding/json", "Marshal").Call(Id("v")),
			Return(Id(unionName).Values(Dict{Id("raw"): Id("raw")})),
		)
		f.Line()
	}
}

// parseTypeCode converts a type string to jennifer Code, handling time.Time imports
func parseTypeCode(typeStr string) Code {
	if typeStr == "time.Time" {
		return Qual("time", "Time")
	}
	if strings.HasPrefix(typeStr, "[]") {
		inner := strings.TrimPrefix(typeStr, "[]")
		return Index().Add(parseTypeCode(inner))
	}
	if strings.HasPrefix(typeStr, "*") {
		inner := strings.TrimPrefix(typeStr, "*")
		return Op("*").Add(parseTypeCode(inner))
	}
	if strings.HasPrefix(typeStr, "map[") {
		// Simple map handling: map[string]any
		if typeStr == "map[string]any" {
			return Map(String()).Any()
		}
	}
	return Id(typeStr)
}
