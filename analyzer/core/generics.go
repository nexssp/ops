package core

import (
	"regexp"
	"strings"
)

var invalidTypeNameRunes = regexp.MustCompile(`[^A-Za-z0-9_$]+`)

func instantiateActionStruct(definition StructDefinition, ref TypeRef, raw map[string]StructDefinition) StructDefinition {
	if len(definition.TypeParams) == 0 || len(definition.TypeParams) != len(ref.TypeArgs) {
		return definition
	}

	instantiated := definition
	instantiated.Fields = append([]FieldContract(nil), definition.Fields...)
	instantiated.TypeParams = nil
	instantiated.CustomName = ""
	instantiated.Qualified = definition.Qualified + "[" + typeArgumentList(ref.TypeArgs) + "]"

	nameParts := make([]string, len(ref.TypeArgs))
	replacements := make(map[string]string, len(ref.TypeArgs))
	for i, argument := range ref.TypeArgs {
		nameParts[i] = genericTypeArgumentName(argument, raw)
		replacements[definition.TypeParams[i]] = genericTypeArgumentTSName(argument, raw)
	}
	instantiated.Name = definition.Name + "_" + strings.Join(nameParts, "_")

	for i := range instantiated.Fields {
		field := &instantiated.Fields[i]
		goType := field.GoType
		if goType == "" {
			goType = field.Type
		}
		for parameter, replacement := range replacements {
			pattern := regexp.MustCompile(`\b` + regexp.QuoteMeta(parameter) + `\b`)
			goType = pattern.ReplaceAllStringFunc(goType, func(string) string { return replacement })
		}
		field.Type = mapGoTypeToTS(goType)
		field.GoType = ""
	}
	return instantiated
}

func analyzerStructDefinitions(structs map[StructKey]StructDefinition) map[string]StructDefinition {
	definitions := make(map[string]StructDefinition, len(structs)*2)
	for _, definition := range structs {
		definitions[definition.Qualified] = definition
		if definition.ImportPath != "" {
			definitions[definition.ImportPath+"."+definition.Name] = definition
		}
	}
	return definitions
}

func typeArgumentList(arguments []TypeRef) string {
	parts := make([]string, len(arguments))
	for i, argument := range arguments {
		parts[i] = argument.String()
	}
	return strings.Join(parts, ", ")
}

func genericTypeArgumentName(ref TypeRef, raw map[string]StructDefinition) string {
	if definition, ok := findStructForTypeRef(ref, raw); ok {
		return typeScriptStructName(definition, raw)
	}
	name := ref.Name
	for _, argument := range ref.TypeArgs {
		name += "_" + genericTypeArgumentName(argument, raw)
	}
	name = invalidTypeNameRunes.ReplaceAllString(name, "_")
	return strings.Trim(name, "_")
}

func genericTypeArgumentTSName(ref TypeRef, raw map[string]StructDefinition) string {
	if definition, ok := findStructForTypeRef(ref, raw); ok {
		return typeScriptStructName(definition, raw)
	}
	if len(ref.TypeArgs) > 0 {
		definition, found := findStructForTypeRef(ref, raw)
		if found {
			return typeScriptStructName(instantiateActionStruct(definition, ref, raw), raw)
		}
	}
	return mapGoTypeToTS(ref.Name)
}

func findStructForTypeRef(ref TypeRef, raw map[string]StructDefinition) (StructDefinition, bool) {
	if ref.Name == "" {
		return StructDefinition{}, false
	}
	if ref.ImportPath != "" {
		if definition, ok := raw[ref.ImportPath+"."+ref.Name]; ok {
			return definition, true
		}
	}
	if ref.Package != "" {
		if definition, ok := raw[ref.Package+"."+ref.Name]; ok {
			return definition, true
		}
	}

	seen := make(map[string]bool)
	var nameMatch StructDefinition
	matches := 0
	for _, definition := range raw {
		if definition.Name != ref.Name || seen[definition.Qualified] {
			continue
		}
		seen[definition.Qualified] = true
		if ref.ImportPath != "" && definition.ImportPath == ref.ImportPath {
			return definition, true
		}
		if ref.Package != "" && definition.Package == ref.Package {
			if ref.Domain == "" || definition.Domain == ref.Domain {
				return definition, true
			}
		}
		nameMatch = definition
		matches++
	}
	if matches == 1 {
		return nameMatch, true
	}
	return StructDefinition{}, false
}

func typeScriptStructName(definition StructDefinition, raw map[string]StructDefinition) string {
	if definition.CustomName != "" {
		return definition.CustomName
	}
	seen := make(map[string]bool)
	for _, candidate := range raw {
		if candidate.Name != definition.Name || seen[candidate.Qualified] {
			continue
		}
		seen[candidate.Qualified] = true
		if candidate.Package != definition.Package {
			return toPascalCase(definition.Package) + definition.Name
		}
	}
	return definition.Name
}
