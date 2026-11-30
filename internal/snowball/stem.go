package snowball

// stemmer is a language's stem routine and the variables its env holds.
type stemmer struct {
	stem         func(*env) int
	sSize, iSize int
}

var stemmers = map[string]stemmer{
	"arabic":     {arabic_stem, arabic_SSize, arabic_ISize},
	"armenian":   {armenian_stem, armenian_SSize, armenian_ISize},
	"basque":     {basque_stem, basque_SSize, basque_ISize},
	"catalan":    {catalan_stem, catalan_SSize, catalan_ISize},
	"danish":     {danish_stem, danish_SSize, danish_ISize},
	"dutch":      {dutch_stem, dutch_SSize, dutch_ISize},
	"english":    {english_stem, english_SSize, english_ISize},
	"finnish":    {finnish_stem, finnish_SSize, finnish_ISize},
	"french":     {french_stem, french_SSize, french_ISize},
	"german":     {german_stem, german_SSize, german_ISize},
	"greek":      {greek_stem, greek_SSize, greek_ISize},
	"hindi":      {hindi_stem, hindi_SSize, hindi_ISize},
	"hungarian":  {hungarian_stem, hungarian_SSize, hungarian_ISize},
	"indonesian": {indonesian_stem, indonesian_SSize, indonesian_ISize},
	"irish":      {irish_stem, irish_SSize, irish_ISize},
	"italian":    {italian_stem, italian_SSize, italian_ISize},
	"lithuanian": {lithuanian_stem, lithuanian_SSize, lithuanian_ISize},
	"nepali":     {nepali_stem, nepali_SSize, nepali_ISize},
	"norwegian":  {norwegian_stem, norwegian_SSize, norwegian_ISize},
	"portuguese": {portuguese_stem, portuguese_SSize, portuguese_ISize},
	"romanian":   {romanian_stem, romanian_SSize, romanian_ISize},
	"russian":    {russian_stem, russian_SSize, russian_ISize},
	"serbian":    {serbian_stem, serbian_SSize, serbian_ISize},
	"spanish":    {spanish_stem, spanish_SSize, spanish_ISize},
	"swedish":    {swedish_stem, swedish_SSize, swedish_ISize},
	"tamil":      {tamil_stem, tamil_SSize, tamil_ISize},
	"turkish":    {turkish_stem, turkish_SSize, turkish_ISize},
	"yiddish":    {yiddish_stem, yiddish_SSize, yiddish_ISize},
}

// Has reports whether there is a stemmer for language (a RediSearch
// language name, lowercase).
func Has(language string) bool {
	_, ok := stemmers[language]
	return ok
}

// Stem returns word stemmed as Snowball's stemmer for language stems it,
// and false when there is no stemmer for language or it fails.
func Stem(language, word string) (string, bool) {
	st, ok := stemmers[language]
	if !ok {
		return word, false
	}
	z := newEnv(word, st.sSize, st.iSize)
	if st.stem(z) < 0 {
		return word, false
	}
	return string(z.p[:z.l]), true
}
