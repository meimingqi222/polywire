// Run with Bun when the mark changes. Release builds use the checked-in PNGs.
import { innerWire, outerWire, wireWidth } from "../../../web/src/components/brandPaths"

process.chdir(import.meta.dir)
const web = "../../../web/public"
const paths = (outer: string, inner: string) =>
  `<path d="${outerWire}" stroke="${outer}"/><path d="${innerWire}" stroke="${inner}"/>`

function svg(size: number, body: string) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 32 32" fill="none" stroke-width="${wireWidth}" stroke-linecap="round">
${body}
</svg>\n`
}

function render(source: string, output: string, size: number) {
  const result = Bun.spawnSync(["rsvg-convert", "-w", String(size), "-h", String(size), "-o", output, source])
  if (!result.success) throw new Error(result.stderr.toString())
}

const tile = `<defs>
  <linearGradient id="porcelain" x2="0" y2="1">
    <stop stop-color="#fff"/><stop offset=".48" stop-color="#f6f7f9"/><stop offset="1" stop-color="#e1e4e9"/>
  </linearGradient>
  <linearGradient id="graphite" x2="0" y2="1">
    <stop stop-color="#454b55"/><stop offset="1" stop-color="#252932"/>
  </linearGradient>
  <linearGradient id="copper" x2="0" y2="1">
    <stop stop-color="#e88551"/><stop offset="1" stop-color="#b74b23"/>
  </linearGradient>
  <filter id="shadow" x="-30%" y="-30%" width="160%" height="160%">
    <feGaussianBlur stdDeviation=".47"/>
  </filter>
  <path id="plate" d="M10.2 3H21.8C26.8 3 29 5.2 29 10.2V21.8C29 26.8 26.8 29 21.8 29H10.2C5.2 29 3 26.8 3 21.8V10.2C3 5.2 5.2 3 10.2 3Z"/>
</defs>
<use href="#plate" fill="#182234" opacity=".24" transform="translate(0 .42)" filter="url(#shadow)"/>
<use href="#plate" fill="url(#porcelain)" stroke="#bec2ca" stroke-width=".075"/>
<use href="#plate" stroke="#fff" opacity=".85" stroke-width=".1" transform="translate(.16 .16) scale(.99)"/>
<g transform="translate(5.12 5.46) scale(.68)">
  <g transform="translate(0 .22)" opacity=".9">${paths("#fff","#fff")}</g>
  ${paths("url(#graphite)","url(#copper)")}
</g>`

await Bun.write("polywire.svg", svg(1024, tile))
await Bun.write("tray.svg", svg(44, paths("black", "black")))
render("polywire.svg", "polywire.png", 1024)
render("tray.svg", "tray.png", 44)
render("polywire.svg", web + "/polywire-180.png", 180)
render("polywire.svg", web + "/polywire-128.png", 128)
const favicon = svg(32, `<style>@media (prefers-color-scheme:dark){path:first-of-type{stroke:#eceef2}path:last-of-type{stroke:#ec9566}}</style>
${paths("#30343b", "#c45e32")}`)
await Bun.write(web + "/polywire.svg", favicon)
render(web + "/polywire.svg", web + "/polywire-32.png", 32)
