package securityfeed

import "slices"

func (p *Publication) Files() map[string][]byte {
	if p == nil {
		return nil
	}
	files := make(map[string][]byte, len(p.files))
	for name, raw := range p.files {
		files[name] = slices.Clone(raw)
	}
	return files
}
