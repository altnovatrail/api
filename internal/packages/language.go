package packages

import (
	"maps"
	"slices"
	"sync"

	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/module-kit/openview"
	"github.com/altnovatrail/spec/types/formatv0"
)

// Spoken is a package's canonical view in one of its languages: the view in
// the text language, with no translations, and the language's tag as the
// manifest writes it.
type Spoken struct {
	View     formatv0.CanonicalView
	Language formatv0.LanguageTag
}

// In is the canonical view of pkg in the text language that screen, a
// well-formed tag of BCP 47 or empty, finds among the package's languages by
// the Lookup of RFC 4647, or else in its explanation language. What a digest
// gives never changes, so a view is built once for a digest and a language and
// kept for the life of the process; a package has a few languages at most. The
// error is a translation that does not hold its texts at their places, which a
// package module-kit read never has.
func In(pkg *modulepackage.Package, screen string) (Spoken, error) {
	language := openview.TextLanguage(pkg.View.Manifest.Languages, screen)
	if len(pkg.View.Translations) == 0 {
		return Spoken{View: pkg.View, Language: language}, nil
	}
	v, _ := spoken.LoadOrStore(spokenKey{digest: pkg.Digest, language: language}, &spokenOnce{})
	once := v.(*spokenOnce)
	once.Do(func() {
		once.view, once.err = openview.InLanguage(pkg.View, language)
	})
	return Spoken{View: once.view, Language: language}, once.err
}

// Languages is each language a package has: its explanation language, then the
// languages of its translations as its manifest orders them.
func Languages(pkg *modulepackage.Package) []formatv0.LanguageTag {
	l := pkg.View.Manifest.Languages
	return append([]formatv0.LanguageTag{l.Explanation}, l.Translations...)
}

// CourseLanguages is the languages of course as a manifest names a module's:
// its explanation language, and the languages of its translations in the order
// of their tags' bytes.
func CourseLanguages(course formatv0.Course) formatv0.Languages {
	return formatv0.Languages{Explanation: course.Languages.Explanation,
		Translations: slices.Sorted(maps.Keys(course.Translations))}
}

var spoken sync.Map

type spokenKey struct {
	digest   formatv0.Digest
	language formatv0.LanguageTag
}

type spokenOnce struct {
	sync.Once
	view formatv0.CanonicalView
	err  error
}
