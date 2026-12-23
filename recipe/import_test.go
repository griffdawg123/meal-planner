package recipe_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/griffdawg123/meal-planner/recipe"
)

func TestParseIngredientLine(t *testing.T) {
	tests := []struct {
		line string
		want recipe.Ingredient
	}{
		{
			line: "250 g spaghetti",
			want: recipe.Ingredient{Name: "spaghetti", Quantity: 250, Unit: "g"},
		},
		{
			line: "200g flour",
			want: recipe.Ingredient{Name: "flour", Quantity: 200, Unit: "g"},
		},
		{
			line: "1 1/2 tbsp olive oil",
			want: recipe.Ingredient{Name: "olive oil", Quantity: 1.5, Unit: "tbsp"},
		},
		{
			line: "½ cup of flour",
			want: recipe.Ingredient{Name: "flour", Quantity: 0.5, Unit: "cup"},
		},
		{
			line: "2 cans crushed tomatoes",
			want: recipe.Ingredient{Name: "crushed tomatoes", Quantity: 2, Unit: "can"},
		},
		{
			line: "3 eggs",
			want: recipe.Ingredient{Name: "eggs", Quantity: 3, Unit: ""},
		},
		{
			line: "salt to taste",
			want: recipe.Ingredient{Name: "salt to taste", Quantity: 1, Unit: ""},
		},
	}

	for _, tc := range tests {
		got := recipe.ParseIngredientLine(tc.line)
		if got != tc.want {
			t.Errorf("ParseIngredientLine(%q) = %+v, want %+v", tc.line, got, tc.want)
		}
	}
}

func TestImportFromURLSchemaOrgJSONLD(t *testing.T) {
	const fixtureHTML = `<!doctype html>
<html>
<head>
  <script type="application/ld+json">
  {
    "@context": "https://schema.org",
    "@graph": [
      {"@type": "WebPage", "name": "Blog"},
      {
        "@type": "Recipe",
        "name": "Garlic Lemon Pasta",
        "description": "Quick &amp; bright weeknight pasta.",
        "author": {"@type": "Person", "name": "Chef Ada"},
        "recipeYield": "4 servings",
        "recipeCuisine": "Italian",
        "suitableForDiet": ["https://schema.org/VegetarianDiet"],
        "recipeIngredient": [
          "400 g spaghetti",
          "3 cloves garlic",
          "2 tbsp olive oil",
          "1 lemon"
        ],
        "recipeInstructions": [
          {"@type": "HowToStep", "text": "Boil spaghetti in salted water."},
          {"@type": "HowToStep", "text": "Toss with garlic, olive oil, and lemon juice."}
        ]
      }
    ]
  }
  </script>
</head>
<body><h1>Garlic Lemon Pasta</h1></body>
</html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pasta":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(fixtureHTML))
		case "/no-recipe":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body><h1>No metadata here</h1></body></html>`))
		case "/forbidden":
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("imports Schema.org Recipe with attribution and parsed ingredients", func(t *testing.T) {
		got, err := recipe.ImportFromURL(context.Background(), srv.URL+"/pasta", srv.Client())
		if err != nil {
			t.Fatalf("ImportFromURL: %v", err)
		}
		if got.Title != "Garlic Lemon Pasta" {
			t.Errorf("Title = %q, want Garlic Lemon Pasta", got.Title)
		}
		if got.Description != "Quick & bright weeknight pasta." {
			t.Errorf("Description = %q", got.Description)
		}
		if got.Portions != 4 {
			t.Errorf("Portions = %d, want 4", got.Portions)
		}
		if got.Source.Type != recipe.Imported || got.Source.SourceURL != srv.URL+"/pasta" || got.Source.Author != "Chef Ada" {
			t.Errorf("Source = %+v", got.Source)
		}
		if len(got.Ingredients) != 4 || got.Ingredients[0] != (recipe.Ingredient{Name: "spaghetti", Quantity: 400, Unit: "g"}) {
			t.Errorf("Ingredients = %+v", got.Ingredients)
		}
		if len(got.Instructions) != 2 {
			t.Errorf("Instructions = %+v", got.Instructions)
		}
		if len(got.Satisfies) != 2 {
			t.Errorf("Satisfies = %+v, want [italian vegetarian]", got.Satisfies)
		}
	})

	t.Run("reports missing Schema.org Recipe metadata cleanly", func(t *testing.T) {
		_, err := recipe.ImportFromURL(context.Background(), srv.URL+"/no-recipe", srv.Client())
		if !errors.Is(err, recipe.ErrNoRecipeMetadata) {
			t.Fatalf("error = %v, want ErrNoRecipeMetadata", err)
		}
	})

	t.Run("reports HTTP 403 cleanly", func(t *testing.T) {
		_, err := recipe.ImportFromURL(context.Background(), srv.URL+"/forbidden", srv.Client())
		if !errors.Is(err, recipe.ErrImportFailed) {
			t.Fatalf("error = %v, want ErrImportFailed", err)
		}
	})

	t.Run("rejects invalid URL schemes", func(t *testing.T) {
		_, err := recipe.ImportFromURL(context.Background(), "file:///etc/passwd", srv.Client())
		if !errors.Is(err, recipe.ErrInvalidInput) {
			t.Fatalf("error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("default client blocks loopback and private addresses", func(t *testing.T) {
		_, err := recipe.ImportFromURL(context.Background(), srv.URL+"/pasta", nil)
		if !errors.Is(err, recipe.ErrImportBlocked) {
			t.Fatalf("nil client on loopback error = %v, want ErrImportBlocked", err)
		}
		for _, blocked := range []string{
			"http://127.0.0.1:80/pasta",
			"http://[::1]:80/pasta",
			"http://169.254.169.254/latest/meta-data/",
			"http://10.0.0.1/pasta",
			"http://100.64.0.1/pasta",
		} {
			_, err := recipe.ImportFromURL(context.Background(), blocked, nil)
			if !errors.Is(err, recipe.ErrImportBlocked) {
				t.Errorf("nil client on %s error = %v, want ErrImportBlocked", blocked, err)
			}
		}
	})

	t.Run("parses unquoted ld+json script type", func(t *testing.T) {
		raw := `<html><head><script type=application/ld+json>{"@type":"Recipe","name":"Toast","recipeIngredient":["2 slices bread"],"recipeInstructions":["Toast bread."]}</script></head></html>`
		got, err := recipe.ParseFromHTML("https://example.com/toast", []byte(raw))
		if err != nil {
			t.Fatalf("ParseFromHTML unquoted type: %v", err)
		}
		if got.Title != "Toast" {
			t.Errorf("Title = %q, want Toast", got.Title)
		}
	})
}
