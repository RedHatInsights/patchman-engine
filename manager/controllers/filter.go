package controllers

import (
	"app/base/database"
	"fmt"
	"net/url"
	"strings"

	"github.com/pkg/errors"
	"gorm.io/gorm"
)

type FilterType int8

const (
	ColumnFilter FilterType = iota
	InventoryFilter
	WorkloadFilter
	TagFilter
)

const (
	OpEq      = "eq"
	OpNeq     = "neq"
	OpGt      = "gt"
	OpLt      = "lt"
	OpGte     = "gte"
	OpLte     = "lte"
	OpBetween = "between"
	OpIn      = "in"
	OpNotIn   = "notin"
	OpNull    = "null"
	OpNotNull = "notnull"
)

type FilterData struct {
	Type     FilterType `json:"-"`
	Operator string     `json:"op"`
	Values   []string   `json:"values"`
}

type Filters map[string]FilterData

// Parse a filter from field name and field value specification
func ParseFilterValue(ftype FilterType, val string) FilterData {
	idx := strings.Index(val, ":")

	var operator string
	var value string

	if idx < 0 {
		operator = OpEq
		value = val
	} else {
		operator = val[:idx]
		value = val[idx+1:]
	}

	values := strings.Split(value, ",")

	return FilterData{
		Type:     ftype,
		Operator: operator,
		Values:   values,
	}
}

func checkValueCount(operator string, nValues int) bool {
	switch operator {
	case OpBetween:
		return nValues == 2
	case OpIn:
		fallthrough
	case OpNotIn:
		return nValues > 0
	default:
		return nValues == 1
	}
}

// Convert a single filter to where clauses
// nolint funlen
func (t *FilterData) ToWhere(fieldName string, attributes database.AttrMap) (string, []any, error) {
	var err error
	transformedOperator, transformedValues, hasNull := t.transformParams(fieldName)
	var values = make([]any, len(transformedValues))
	for i, v := range transformedValues {
		fieldInfo, found := attributes[fieldName]
		if !found {
			return "", nil, errors.Errorf("Unknown field: %s", fieldName)
		}

		values[i], err = fieldInfo.Parser(v)
		if err != nil {
			return "", nil, errors.Wrapf(err, "Invalid filter value %s for %s", v, fieldName)
		}
	}

	if !checkValueCount(transformedOperator, len(transformedValues)) {
		return "", nil,
			errors.Errorf("Invalid number of values: %v for operator '%s'", len(t.Values), t.Operator)
	}
	// We need to look up expression used to create the attribute, because FROM clause can't contain
	// column aliases
	switch transformedOperator {
	case OpEq:
		return fmt.Sprintf("%s = ? ", attributes[fieldName].DataQuery), values, nil
	case OpNeq:
		return fmt.Sprintf("%s <> ? ", attributes[fieldName].DataQuery), values, nil
	case OpGt:
		return fmt.Sprintf("%s > ? ", attributes[fieldName].DataQuery), values, nil
	case OpLt:
		return fmt.Sprintf("%s < ? ", attributes[fieldName].DataQuery), values, nil
	case OpGte:
		return fmt.Sprintf("%s >= ? ", attributes[fieldName].DataQuery), values, nil
	case OpLte:
		return fmt.Sprintf("%s <= ? ", attributes[fieldName].DataQuery), values, nil
	case OpBetween:
		return fmt.Sprintf("%s BETWEEN ? AND ? ", attributes[fieldName].DataQuery), values, nil
	case OpIn:
		if hasNull {
			return fmt.Sprintf("(%s IN ? OR %s IS NULL) ",
				attributes[fieldName].DataQuery, attributes[fieldName].DataQuery), []any{values}, nil
		}
		return fmt.Sprintf("%s IN (?) ", attributes[fieldName].DataQuery), []any{values}, nil
	case OpNotIn:
		if hasNull {
			return fmt.Sprintf("(%s NOT IN ? AND %s IS NOT NULL) ",
				attributes[fieldName].DataQuery, attributes[fieldName].DataQuery), []any{values}, nil
		}
		return fmt.Sprintf("%s NOT IN (?) ", attributes[fieldName].DataQuery), []any{values}, nil
	case OpNull:
		return fmt.Sprintf("%s IS NULL ", attributes[fieldName].DataQuery), []any{}, nil
	case OpNotNull:
		return fmt.Sprintf("%s IS NOT NULL ", attributes[fieldName].DataQuery), []any{}, nil
	default:
		return "", []any{}, errors.Errorf("Unknown filter : %s", t.Operator)
	}
}

func (t *FilterData) transformParams(fieldName string) (
	transformedOperator string, transformedValues []string, hasNull bool) {
	if len(t.Values) == 1 && (t.Values[0] == OpNull || t.Values[0] == OpNotNull) {
		// handle special cases filter=null and filter=notnull
		return t.Values[0], []string{"0"}, false
	}
	// special case, in advisory_type_name filter expand "other" into list of what we mean by other
	valuesToProcess := t.Values
	operatorToUse := t.Operator
	if fieldName == "advisory_type_name" {
		transformedValues = make([]string, 0, len(t.Values))
		for _, originalValue := range t.Values {
			if originalValue == "other" {
				transformedValues = append(transformedValues, database.OtherAdvisoryTypes...)
			} else {
				transformedValues = append(transformedValues, originalValue)
			}
		}
		// If "other" was expanded, use the expanded list for further processing
		if len(transformedValues) != len(t.Values) {
			valuesToProcess = transformedValues
			// Convert operator if needed
			switch t.Operator {
			case OpEq:
				operatorToUse = OpIn
			case OpNeq:
				operatorToUse = OpNotIn
			default:
				operatorToUse = t.Operator
			}
		}
	}

	if fieldName == "severity" && (t.Operator == OpIn || t.Operator == OpNotIn) {
		valuesToProcess, hasNull = separateNullFromValues(valuesToProcess)
	}
	return operatorToUse, valuesToProcess, hasNull
}

func separateNullFromValues(values []string) (regularValues []string, hasNull bool) {
	hasNullValue := false

	for _, v := range values {
		if v == "null" {
			hasNullValue = true
		} else {
			regularValues = append(regularValues, v)
		}
	}

	if hasNullValue && len(regularValues) == 0 {
		return []string{"0"}, false
	}

	// null mixed with values e.g. in:2,null
	if hasNullValue && len(regularValues) > 0 {
		return regularValues, true
	}
	return regularValues, false
}

func (t Filters) ToQueryParams() string {
	parts := make([]string, 0, len(t))
	for name, v := range t {
		if v.Type == TagFilter {
			if len(v.Values) == 0 {
				parts = append(parts, "tags="+name)
			}
			for _, value := range v.Values {
				parts = append(parts, fmt.Sprintf("tags=%s=%s", name, url.QueryEscape(value)))
			}
			continue
		}
		parts = append(parts, fmt.Sprintf("filter[%s]=%s:%s", name, v.Operator, strings.Join(v.Values, ",")))
	}
	return strings.Join(parts, "&")
}

func (t Filters) Apply(tx *gorm.DB, fields database.AttrMap) (*gorm.DB, error) {
	for name, f := range t {
		if f.Type != ColumnFilter {
			continue
		}
		query, args, err := f.ToWhere(name, fields)
		if err != nil {
			return nil, err
		}
		tx = tx.Where(query, args...)
	}
	return tx, nil
}

func (t Filters) Update(ftype FilterType, key string, value string) {
	data := ParseFilterValue(ftype, value)
	if fdata, ok := t[key]; ok {
		data.Values = append(data.Values, fdata.Values...)
	}
	t[key] = data
}
