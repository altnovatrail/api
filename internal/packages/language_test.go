package packages_test

import (
	"testing"

	"github.com/altnovatrail/spec/types/formatv0"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
)

func TestAPackageSpeaksTheLanguageItsScreenFinds(t *testing.T) {
	pkg := packagestest.Translated(t, "choices")
	for screen, want := range map[string]formatv0.LanguageTag{"": "en", "ru": "ru", "ru-RU": "ru", "RU": "ru", "de": "en", "en-GB": "en"} {
		spoken, err := packages.In(pkg, screen)
		if err != nil || spoken.Language != want {
			t.Fatalf("In(%q) = %s, %v; want %s", screen, spoken.Language, err, want)
		}
		title := map[formatv0.LanguageTag]formatv0.Text{"en": "Choosing", "ru": "Выбор"}[want]
		if spoken.View.Manifest.Title != title || spoken.View.Translations != nil {
			t.Errorf("In(%q) gives the title %q, translations %v; want %q and none", screen, spoken.View.Manifest.Title, spoken.View.Translations, title)
		}
	}
	again, _ := packages.In(pkg, "ru")
	if again.View.Tasks["pick"].Items[0].AnswerSlots[0].Check.Key == nil || *again.View.Tasks["pick"].Items[0].AnswerSlots[0].Check.Key != "три и четыре" {
		t.Errorf("the key of pick in Russian = %v; want the Russian option at its place", again.View.Tasks["pick"].Items[0].AnswerSlots[0].Check.Key)
	}
	if got := packages.Languages(pkg); len(got) != 2 || got[0] != "en" || got[1] != "ru" {
		t.Errorf("Languages = %v; want [en ru]", got)
	}
}

func TestAPackageWithNoTranslationSpeaksItsExplanationLanguage(t *testing.T) {
	pkg := packagestest.Own(t, "choices")
	spoken, err := packages.In(pkg, "ru")
	if err != nil || spoken.Language != "en" || spoken.View.Manifest.Title != "Choosing" {
		t.Errorf("In(ru) = %s %q, %v; want en", spoken.Language, spoken.View.Manifest.Title, err)
	}
}

func TestACourseNamesItsLanguages(t *testing.T) {
	c := formatv0.Course{Languages: formatv0.CourseLanguages{Explanation: "en"},
		Translations: map[formatv0.LanguageTag]formatv0.CourseTranslation{"ru": {}, "de": {}}}
	got := packages.CourseLanguages(c)
	if got.Explanation != "en" || len(got.Translations) != 2 || got.Translations[0] != "de" || got.Translations[1] != "ru" {
		t.Errorf("CourseLanguages = %+v; want en, then de and ru", got)
	}
}
