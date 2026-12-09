package text

import "golang.org/x/image/font/sfnt"

func (s *System) openNamedFont(filename, postscript string) *source {
	sharedFontMu.Lock()
	for key, cached := range sharedFontCache {
		if key.path == filename && s.matchesFontName(cached.font, cached.singleFace, postscript) {
			src := s.retainFontLocked(key, cached)
			sharedFontMu.Unlock()
			return src
		}
	}
	sharedFontMu.Unlock()

	r, file, err := openFontFile(filename)
	if err != nil {
		return nil
	}
	collection, err := sfnt.ParseCollectionReaderAt(r)
	if err == nil {
		singleFace := collection.NumFonts() == 1
		for i := 0; i < collection.NumFonts(); i++ {
			f, err := collection.Font(i)
			if err != nil {
				continue
			}
			if s.matchesFontName(f, singleFace, postscript) {
				return s.shareFont(candidate{path: filename, index: i}, f, file, singleFace)
			}
		}
	}
	file.Close()
	return nil
}

func (s *System) matchesFontName(f *sfnt.Font, singleFace bool, postscript string) bool {
	if singleFace {
		return true
	}
	name, _ := f.Name(&s.buffer, sfnt.NameIDPostScript)
	return name == postscript
}
