package main

import (
	"testing"

	"go.cluion.com/cluvarc/benchmarks/compare/scenario"
)

func BenchmarkScenario(b *testing.B) { scenario.Bench(b, handler) }
