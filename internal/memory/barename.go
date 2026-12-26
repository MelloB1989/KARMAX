package memory

// BareName is a folded name (store.AliasKey) without the honorifics said with
// it, as the folders of people compare names.
func BareName(key string) string { return bareName(key) }
