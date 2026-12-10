package recipe_test

import (
	"errors"
	"math"
	"testing"

	"github.com/griffdawg123/meal-planner/recipe"
)

func manualRecipe() recipe.Recipe {
	return recipe.Recipe{
		Title:        "Fried rice",
		Portions:     4,
		Ingredients:  []recipe.Ingredient{{Name: "rice", Quantity: 400, Unit: "g"}, {Name: "egg", Quantity: 2}},
		Instructions: []string{"Cook the rice.", "Fry the egg."},
		Source:       recipe.Source{Type: recipe.Manual},
	}
}

func TestRecipeValidateAccepts(t *testing.T) {
	tests := []struct {
		name   string
		recipe recipe.Recipe
	}{
		{"manual recipe", manualRecipe()},
		{"counted ingredient with no unit", func() recipe.Recipe {
			r := manualRecipe()
			r.Ingredients = []recipe.Ingredient{{Name: "egg", Quantity: 2}}
			return r
		}()},
		{"imported recipe with author", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Imported, SourceURL: "https://example.com/fried-rice", Author: "Jamie"}
			return r
		}()},
		{"imported recipe without author", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Imported, SourceURL: "https://example.com/fried-rice"}
			return r
		}()},
		{"generated recipe", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Generated, Model: "openai/gpt-4o", GeneratedAt: "2026-10-06T18:00:00Z"}
			return r
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.recipe.Validate(); err != nil {
				t.Fatalf("validate %+v: %v", tt.recipe, err)
			}
		})
	}
}

func TestRecipeValidateRejects(t *testing.T) {
	tests := []struct {
		name   string
		recipe recipe.Recipe
	}{
		{"blank title", func() recipe.Recipe {
			r := manualRecipe()
			r.Title = " \t"
			return r
		}()},
		{"zero portions", func() recipe.Recipe {
			r := manualRecipe()
			r.Portions = 0
			return r
		}()},
		{"negative portions", func() recipe.Recipe {
			r := manualRecipe()
			r.Portions = -1
			return r
		}()},
		{"no ingredients", func() recipe.Recipe {
			r := manualRecipe()
			r.Ingredients = nil
			return r
		}()},
		{"ingredient with no name", func() recipe.Recipe {
			r := manualRecipe()
			r.Ingredients = []recipe.Ingredient{{Name: " ", Quantity: 1}}
			return r
		}()},
		{"ingredient with zero quantity", func() recipe.Recipe {
			r := manualRecipe()
			r.Ingredients = []recipe.Ingredient{{Name: "rice", Quantity: 0}}
			return r
		}()},
		{"ingredient with negative quantity", func() recipe.Recipe {
			r := manualRecipe()
			r.Ingredients = []recipe.Ingredient{{Name: "rice", Quantity: -400, Unit: "g"}}
			return r
		}()},
		{"ingredient with infinite quantity", func() recipe.Recipe {
			r := manualRecipe()
			r.Ingredients = []recipe.Ingredient{{Name: "rice", Quantity: math.Inf(1), Unit: "g"}}
			return r
		}()},
		{"no instructions", func() recipe.Recipe {
			r := manualRecipe()
			r.Instructions = nil
			return r
		}()},
		{"blank instruction step", func() recipe.Recipe {
			r := manualRecipe()
			r.Instructions = []string{"Cook the rice.", " "}
			return r
		}()},
		{"unrecognized source type", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: "scanned"}
			return r
		}()},
		{"manual source with import provenance", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Manual, SourceURL: "https://example.com"}
			return r
		}()},
		{"manual source with generation provenance", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Manual, Model: "openai/gpt-4o"}
			return r
		}()},
		{"imported source without a URL", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Imported, Author: "Jamie"}
			return r
		}()},
		{"imported source with generation provenance", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Imported, SourceURL: "https://example.com", Model: "openai/gpt-4o"}
			return r
		}()},
		{"generated source without a model", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Generated, GeneratedAt: "2026-10-06T18:00:00Z"}
			return r
		}()},
		{"generated source without a generation time", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Generated, Model: "openai/gpt-4o"}
			return r
		}()},
		{"generated source with a malformed generation time", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Generated, Model: "openai/gpt-4o", GeneratedAt: "2026-10-06"}
			return r
		}()},
		{"generated source with import provenance", func() recipe.Recipe {
			r := manualRecipe()
			r.Source = recipe.Source{Type: recipe.Generated, Model: "openai/gpt-4o", GeneratedAt: "2026-10-06T18:00:00Z", SourceURL: "https://example.com"}
			return r
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.recipe.Validate(); !errors.Is(err, recipe.ErrInvalidInput) {
				t.Fatalf("validate %+v: got %v, want ErrInvalidInput", tt.recipe, err)
			}
		})
	}
}

func TestIngredientValidate(t *testing.T) {
	if err := (recipe.Ingredient{Name: "rice", Quantity: 400, Unit: "g"}).Validate(); err != nil {
		t.Fatalf("validate well-formed ingredient: %v", err)
	}
	if err := (recipe.Ingredient{Name: "egg", Quantity: 2}).Validate(); err != nil {
		t.Fatalf("validate counted ingredient: %v", err)
	}
	if (recipe.Ingredient{Quantity: 1}).Validate() == nil {
		t.Fatal("validate ingredient with no name: want error, got nil")
	}
	if (recipe.Ingredient{Name: "rice", Quantity: 0}).Validate() == nil {
		t.Fatal("validate ingredient with zero quantity: want error, got nil")
	}
}
