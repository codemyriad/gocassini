# Conference recording viewer

The conference page expects the public viewer at `/embed/v1/viewer.js` on
the site's host. The site owner supplies that path. The static site does
not store a second copy of the viewer.

To preview the page with a local viewer, build both from the repository root
and put the viewer in the generated site before serving it.

```sh
npm ci
npm run build:public -w cassini-viewer
npm ci --prefix cassini-microsite
npm run build --prefix cassini-microsite
mkdir -p cassini-microsite/dist/embed/v1
cp -R cassini-viewer/dist/public/. cassini-microsite/dist/embed/v1/
python3 -m http.server 4178 --bind 127.0.0.1 --directory cassini-microsite/dist
```

Open `http://127.0.0.1:4178/nextcloud-conf-2026/`. For a release archive
or an independent site, see [Updating the public viewer](../cassini-viewer/README.md#updating-the-public-viewer).
