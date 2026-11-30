package llm

import (
	"strings"
	"testing"
)

func validCodexCatalogEntry(slug string) codexModelEntry {
	return codexModelEntry{
		Slug:                       slug,
		DisplayName:                slug,
		SupportedReasoningLevels:   []codexReasoningLevel{},
		ShellType:                  codexCatalogShellType,
		Visibility:                 codexCatalogVisibility,
		SupportedInAPI:             true,
		BaseInstructions:           "You are Codex.",
		SupportsReasoningSummaries: false,
		TruncationPolicy:           codexTruncationPolicy{Mode: codexTruncationMode, Limit: codexTruncationLimit},
		ExperimentalSupportedTools: []string{},
		InputModalities:            []string{"text"},
	}
}

func TestValidateCodexCatalog(t *testing.T) {
	t.Run("first entry without reasoning levels does not skip required field check on later entry", func(t *testing.T) {
		first := validCodexCatalogEntry("m1")
		second := validCodexCatalogEntry("m2")
		second.DisplayName = ""

		err := validateCodexCatalog([]codexModelEntry{first, second})
		if err == nil {
			t.Fatal("expected error for missing display_name on entry 1, got nil")
		}
		if !strings.Contains(err.Error(), "entry 1") || !strings.Contains(err.Error(), "display_name") {
			t.Fatalf("err = %v, want entry 1 display_name error", err)
		}
	})

	t.Run("first entry without reasoning levels does not skip reasoning validation on later entry", func(t *testing.T) {
		first := validCodexCatalogEntry("m1")
		second := validCodexCatalogEntry("m2")
		second.SupportedReasoningLevels = []codexReasoningLevel{{Effort: "high", Description: codexReasoningLevelDesc}}
		second.DefaultReasoningLevel = ""

		err := validateCodexCatalog([]codexModelEntry{first, second})
		if err == nil {
			t.Fatal("expected error for missing default_reasoning_level on entry 1, got nil")
		}
		if !strings.Contains(err.Error(), "entry 1") || !strings.Contains(err.Error(), "default_reasoning_level") {
			t.Fatalf("err = %v, want entry 1 default_reasoning_level error", err)
		}

		second.DefaultReasoningLevel = "medium"
		err = validateCodexCatalog([]codexModelEntry{first, second})
		if err == nil {
			t.Fatal("expected error for invalid default_reasoning_level on entry 1, got nil")
		}
		if !strings.Contains(err.Error(), "entry 1") || !strings.Contains(err.Error(), "default_reasoning_level") {
			t.Fatalf("err = %v, want entry 1 default_reasoning_level error", err)
		}
	})

	t.Run("first entry without reasoning levels participates in duplicate slug check against later entry without reasoning", func(t *testing.T) {
		first := validCodexCatalogEntry("dup")
		second := validCodexCatalogEntry("dup")

		err := validateCodexCatalog([]codexModelEntry{first, second})
		if err == nil {
			t.Fatal("expected duplicate slug error on entry 1, got nil")
		}
		if !strings.Contains(err.Error(), "entry 1") || !strings.Contains(err.Error(), "duplicate model slug") {
			t.Fatalf("err = %v, want entry 1 duplicate model slug error", err)
		}
	})

	t.Run("first entry without reasoning levels participates in duplicate slug check against later entry with reasoning", func(t *testing.T) {
		first := validCodexCatalogEntry("dup")
		second := validCodexCatalogEntry("dup")
		second.SupportedReasoningLevels = []codexReasoningLevel{{Effort: "high", Description: codexReasoningLevelDesc}}
		second.DefaultReasoningLevel = "high"

		err := validateCodexCatalog([]codexModelEntry{first, second})
		if err == nil {
			t.Fatal("expected duplicate slug error on entry 1, got nil")
		}
		if !strings.Contains(err.Error(), "entry 1") || !strings.Contains(err.Error(), "duplicate model slug") {
			t.Fatalf("err = %v, want entry 1 duplicate model slug error", err)
		}
	})

	t.Run("middle entry without reasoning levels does not skip duplicate slug check on third entry", func(t *testing.T) {
		first := validCodexCatalogEntry("m1")
		first.SupportedReasoningLevels = []codexReasoningLevel{{Effort: "low", Description: codexReasoningLevelDesc}}
		first.DefaultReasoningLevel = "low"
		second := validCodexCatalogEntry("m2")
		third := validCodexCatalogEntry("m1")

		err := validateCodexCatalog([]codexModelEntry{first, second, third})
		if err == nil {
			t.Fatal("expected duplicate slug error on entry 2, got nil")
		}
		if !strings.Contains(err.Error(), "entry 2") || !strings.Contains(err.Error(), "duplicate model slug") {
			t.Fatalf("err = %v, want entry 2 duplicate model slug error", err)
		}
	})

	t.Run("entry without reasoning levels rejects non-empty default_reasoning_level", func(t *testing.T) {
		first := validCodexCatalogEntry("m1")
		first.DefaultReasoningLevel = "high"

		err := validateCodexCatalog([]codexModelEntry{first})
		if err == nil {
			t.Fatal("expected error for default_reasoning_level without supported_reasoning_levels, got nil")
		}
		if !strings.Contains(err.Error(), "is set without supported_reasoning_levels") {
			t.Fatalf("err = %v, want is set without supported_reasoning_levels error", err)
		}
	})

	t.Run("valid multi-model catalog with mixed reasoning levels passes", func(t *testing.T) {
		first := validCodexCatalogEntry("m1")
		second := validCodexCatalogEntry("m2")
		second.SupportedReasoningLevels = []codexReasoningLevel{{Effort: "high", Description: codexReasoningLevelDesc}}
		second.DefaultReasoningLevel = "high"

		if err := validateCodexCatalog([]codexModelEntry{first, second}); err != nil {
			t.Fatalf("validateCodexCatalog() unexpected error = %v", err)
		}
	})
}
