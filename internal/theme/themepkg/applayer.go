package themepkg

// AppLayer is what a store's installed apps add to its theme (specs-v2/43):
// app blocks merchants place in sections that accept {"type": "@app"}, and
// app embeds the platform puts in every page.
type AppLayer struct {
	// Key changes whenever the files or embeds do (installs, versions,
	// embed settings): the renderer caches the merged theme under it.
	Key string
	// Files: blocks/@app/<app>/<block>.liquid and embeds/@app/<app>/<embed>.liquid.
	Files map[string][]byte
	// Assets: app handle → where its assets are served (…/assets/ prefix).
	Assets map[string]string
	// Embeds switched on, in order.
	Embeds []AppEmbed
}

// AppEmbed is an app embed switched on in a store.
type AppEmbed struct {
	App      string         // app handle
	Handle   string         // embed handle
	Target   string         // head | body
	Settings map[string]any // the store's values (defaults fill the rest)
}

// EmbedPath is where an embed's Liquid lives in the merged theme.
func EmbedPath(app, handle string) string { return "embeds/@app/" + app + "/" + handle + ".liquid" }

// AppBlockPath is where an app block's Liquid lives in the merged theme.
func AppBlockPath(app, handle string) string {
	return "blocks/" + AppBlockPrefix + app + "/" + handle + ".liquid"
}
