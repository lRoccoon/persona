// Package memoryapp decodes and validates one memory extension's memory.entries
// wire entry (schema/extension/memory.schema.json): the schema bounds, the
// closed enums and the optional where/who/when applicability triple. It is the
// pure, effect-free component the assistant root package's memory assembler
// calls; the later assembly-time applicability check (H2) builds on the same
// decoded triple.
//
//persona:layer library
package memoryapp
