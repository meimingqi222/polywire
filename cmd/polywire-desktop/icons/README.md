# Polywire 图标

两条线路共用 32 × 32 坐标系，几何定义在 `web/src/components/brandPaths.ts`。

- Web 界面通过 `BrandMark.tsx` 内联绘制，配色随应用主题变化。
- 浏览器使用 `web/public/polywire.svg`，配色随系统变化。32 像素 PNG 用于兼容，180 像素版用于触屏快捷方式。
- 桌面应用嵌入 1024 像素彩色图标。macOS 菜单栏使用 44 像素透明单色模板，由系统着色。

修改路径或底板后，从仓库根目录执行以下命令。生成资源需要 Bun 和 librsvg 提供的 `rsvg-convert`，普通构建直接使用已生成的资源。

```sh
bun cmd/polywire-desktop/icons/render.ts
make build build-desktop
```

macOS 构建会把各尺寸图标打包为 ICNS 并生成 `bin/Polywire.app`。
