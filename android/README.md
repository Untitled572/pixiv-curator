# PixC 安卓客户端（Pixiv Curator 专用）

仿照 PicHub 安卓端交互打造的 Pixiv Curator 专用客户端，支持 Android 10 及以上设备。

## 功能特性

- **直连 Pixiv Curator**：无需图源选择，填写服务地址（如 `https://pix.example.org`）即可使用。
- **默认加载 `large` 大图，长按/点击保存下载原图**：浏览时默认请求 `/i/{id}/{page}?format=image&size=large` 保证流畅加载；长按图片或点击下载图标时请求 `size=original` 保存无损原图到 `Pictures/PixC`（支持自定义目录）。
- **多图分页浏览**：遇到多页插画时自动显示分页条（工具栏收起时右上角保留轻量页码胶囊），支持翻看作品的所有已收录页面并自动缓存当前作品已读页。
- **普通赞踩 + 独立 Pixiv 红心**：
  - 在设置中开启「启用赞踩与 Pixiv 红心」并填入管理 Token（AndroidKeyStore 加密存储）。
  - 👍 / 👎 仅作用于本地抽图权重（可再次点击取消）。
  - ❤️ 红心按钮调用 `POST /admin/api/artworks/{id}/bookmark`，将作品加入 Pixiv 远端收藏队列（优先同步给网页端勾选了红心同步的账号，未勾选时默认公开收藏到默认账号）。
- **手势与布局**：左滑下一张、右滑回看上一张、竖屏上滑展开/下滑收起工具栏、横屏工具栏在右侧；支持完整显示 / 铺满屏幕、方向筛选（自适应 / 不限 / 横图 / 竖图 / 方图）及作品详情展示。

## 本地构建

需要 JDK 17+ 与 Android SDK Platform 36：

```sh
./gradlew :app:testDebugUnitTest :app:assembleDebug
```

调试安装包位于 `app/build/outputs/apk/debug/app-debug.apk`。
