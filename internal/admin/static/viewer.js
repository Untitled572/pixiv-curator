(() => {
  "use strict";

  const ratings = { safe: "全年龄", r18: "R18", r18g: "R18", unknown: "分级未知" };
  const aiStatuses = { non_ai: "非 AI", ai: "AI", unknown: "AI 状态未知" };
  let dialog = null;
  let state = null;
  let imageGeneration = 0;
  let image;
  let status;
  let dimensions;
  let pageStatus;
  let previousButton;
  let nextButton;
  let pixivLink;
  let imageLink;
  let imageInput;
  let titleNode;
  let artistNode;
  let tagsNode;
  let collectionButton;
  let collectionStatus;
  let collectionAPI = null;

  function element(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  function positiveID(value) {
    const text = String(value ?? "");
    if (!/^[1-9][0-9]*$/.test(text)) return null;
    const number = Number(text);
    return Number.isSafeInteger(number) && number > 0 ? text : null;
  }

  function ensureDialog() {
    if (dialog) return;
    dialog = element("dialog", "pixiv-viewer-dialog");
    dialog.setAttribute("aria-labelledby", "pixiv-viewer-title");
    const shell = element("section", "pixiv-viewer-shell");
    const header = element("header", "pixiv-viewer-header");
    const heading = element("div", "pixiv-viewer-heading");
    heading.append(element("p", "pixiv-viewer-eyebrow", "作品大图"));
    titleNode = element("h2", "pixiv-viewer-title");
    titleNode.id = "pixiv-viewer-title";
    artistNode = element("p", "pixiv-viewer-artist");
    heading.append(titleNode, artistNode);
    const closeButton = element("button", "pixiv-viewer-close", "关闭");
    closeButton.type = "button";
    closeButton.setAttribute("aria-label", "关闭大图");
    closeButton.addEventListener("click", () => closeViewer());
    const headerActions = element("div", "pixiv-viewer-actions");
    collectionButton = element("button", "pixiv-viewer-page-button pixiv-viewer-collection", "读取采集状态…");
    collectionButton.type = "button";
    collectionButton.hidden = true;
    collectionButton.addEventListener("click", toggleCollection);
    headerActions.append(collectionButton, closeButton);
    header.append(heading, headerActions);
    collectionStatus = element("p", "pixiv-viewer-collection-status");
    collectionStatus.setAttribute("role", "status");
    collectionStatus.hidden = true;

    const metadata = element("div", "pixiv-viewer-metadata");
    const classification = element("div", "pixiv-viewer-classification");
    metadata.append(classification);
    tagsNode = element("div", "pixiv-viewer-tags");
    metadata.append(tagsNode);

    const frame = element("div", "pixiv-viewer-frame");
    image = document.createElement("img");
    image.className = "pixiv-viewer-image";
    image.alt = "Pixiv 作品大图";
    image.decoding = "async";
    image.fetchPriority = "high";
    image.hidden = true;
    status = element("p", "pixiv-viewer-status", "尚未加载图片");
    dimensions = element("p", "pixiv-viewer-dimensions", "");
    const retryButton = element("button", "pixiv-viewer-retry", "重新加载");
    retryButton.type = "button";
    retryButton.hidden = true;
    retryButton.addEventListener("click", () => loadImage());
    frame.append(image, status, dimensions, retryButton);

    const footer = element("footer", "pixiv-viewer-footer");
    const pager = element("div", "pixiv-viewer-pager");
    previousButton = element("button", "pixiv-viewer-page-button", "上一页");
    previousButton.type = "button";
    previousButton.addEventListener("click", () => changePage(-1));
    pageStatus = element("span", "pixiv-viewer-page-status", "");
    nextButton = element("button", "pixiv-viewer-page-button", "下一页");
    nextButton.type = "button";
    nextButton.addEventListener("click", () => changePage(1));
    pager.append(previousButton, pageStatus, nextButton);

    const links = element("div", "pixiv-viewer-links");
    pixivLink = element("a", "pixiv-viewer-link", "在 Pixiv 打开作品");
    pixivLink.target = "_blank";
    pixivLink.rel = "noopener noreferrer";
    imageLink = element("a", "pixiv-viewer-link", "查看原图");
    imageLink.target = "_blank";
    imageLink.rel = "noopener noreferrer";
    imageInput = document.createElement("input");
    imageInput.className = "pixiv-viewer-url";
    imageInput.type = "text";
    imageInput.readOnly = true;
    imageInput.setAttribute("aria-label", "原图固定链接");
    links.append(pixivLink, imageLink, imageInput);
    footer.append(pager, links);

    shell.append(header, collectionStatus, metadata, frame, footer);
    dialog.append(shell);
    dialog.addEventListener("click", (event) => {
      if (event.target !== dialog) return;
      const bounds = dialog.getBoundingClientRect();
      const outside = event.clientX < bounds.left || event.clientX > bounds.right || event.clientY < bounds.top || event.clientY > bounds.bottom;
      if (outside) closeViewer();
    });
    dialog.addEventListener("cancel", () => stopImage());
    dialog.addEventListener("close", () => {
      stopImage();
      state = null;
    });
    document.body.append(dialog);
  }

  async function readCollection() {
    const current = state;
    collectionStatus.hidden = true;
    collectionButton.hidden = !current?.artistId || !collectionAPI;
    if (collectionButton.hidden) return;
    collectionButton.disabled = true;
    collectionButton.textContent = "读取采集状态…";
    try {
      const artist = await collectionAPI.loadArtist(current.artistId);
      if (state !== current) return;
      current.artist = artist;
      renderCollection();
    } catch (_) {
      if (state !== current) return;
      collectionButton.textContent = "采集状态暂不可用";
    }
  }
  function renderCollection() {
    if (!state?.artist) return;
    collectionButton.disabled = state.artist.review_status !== "approved";
    collectionButton.textContent = collectionButton.disabled ? "作者尚未加入图库" : state.artist.collection_enabled ? "暂停该作者采集" : "恢复该作者采集";
    collectionButton.title = state.artist.collection_enabled ? "暂停会删除该作者的作品、图片链接和相关历史，恢复后重新采集" : "恢复后重新采集作品";
    collectionButton.setAttribute("aria-pressed", String(!!state.artist.collection_enabled));
  }
  async function toggleCollection() {
    const current = state;
    if (!current?.artist || collectionButton.disabled) return;
    const enabled = !current.artist.collection_enabled;
    collectionButton.disabled = true;
    collectionStatus.hidden = false;
    collectionStatus.textContent = "正在保存…";
    try {
      await collectionAPI.setCollection(current.artistId, enabled);
      if (state !== current) return;
      current.artist.collection_enabled = enabled;
      collectionStatus.textContent = enabled ? "已恢复该作者采集" : "已停止采集和供图，并清理作品与链接";
      collectionAPI.onChange?.(current.artist);
    } catch (_) {
      if (state !== current) return;
      collectionStatus.textContent = "保存失败，请重试。";
    } finally { if (state === current) renderCollection(); }
  }

  function thumbnailURL() {
    return `/admin/api/previews/${state.id}/${state.pageIndex}`;
  }

  function largeURL() {
    return `/admin/api/previews/${state.id}/${state.pageIndex}?size=large`;
  }

  function originalURL() {
    return `/admin/api/previews/${state.id}/${state.pageIndex}?size=original`;
  }

  function stopImage() {
    imageGeneration++;
    if (!image) return;
    image.onload = null;
    image.onerror = null;
    image.removeAttribute("src");
    image.hidden = true;
  }

  function loadImage() {
    if (!state || !dialog?.open) return;
    stopImage();
    const generation = imageGeneration;
    const thumb = thumbnailURL();
    const large = largeURL();
    const original = originalURL();
    image.alt = `${state.title || `作品 ${state.id}`} 大图`;
    image.hidden = true;
    dimensions.textContent = "";
    status.hidden = false;
    status.textContent = "正在读取高清大图…";
    const retryButton = dialog.querySelector(".pixiv-viewer-retry");
    retryButton.hidden = true;

    let largeLoaded = false;
    let showingThumb = false;
    image.onload = () => {
      if (generation !== imageGeneration || !state || !dialog.open || largeLoaded) return;
      showingThumb = true;
      image.hidden = false;
      status.hidden = false;
      status.textContent = "已先显示压缩预览，正在加载高清大图…";
    };
    image.onerror = () => {
      if (generation !== imageGeneration || !state || !dialog.open || largeLoaded) return;
      showingThumb = false;
    };
    image.src = thumb;

    const loader = new Image();
    loader.decoding = "async";
    loader.fetchPriority = "high";
    loader.onload = () => {
      if (generation !== imageGeneration || !state || !dialog.open) return;
      largeLoaded = true;
      image.onload = null;
      image.onerror = null;
      image.src = large;
      image.hidden = false;
      dimensions.textContent = `${loader.naturalWidth} × ${loader.naturalHeight}`;
      status.hidden = true;
      retryButton.hidden = true;
    };
    loader.onerror = () => {
      if (generation !== imageGeneration || !state || !dialog.open) return;
      if (showingThumb) {
        status.hidden = false;
        status.textContent = "高清大图读取失败，当前显示压缩预览。";
      } else {
        image.hidden = true;
        dimensions.textContent = "";
        status.hidden = false;
        status.textContent = "大图读取失败；当前作品与图片链接仍保留。";
      }
      retryButton.hidden = false;
    };
    loader.src = large;

    imageInput.value = `${location.origin}${original}`;
    imageLink.href = original;
  }

  function render() {
    titleNode.textContent = state.title || `作品 ${state.id}`;
    artistNode.textContent = state.artistName || "";
    pixivLink.href = `https://www.pixiv.net/artworks/${state.id}`;
    const metadata = dialog.querySelector(".pixiv-viewer-classification");
    metadata.replaceChildren(
      element("span", "pixiv-viewer-chip", `ID ${state.id}`),
      element("span", "pixiv-viewer-chip", ratings[state.rating] || "分级未知"),
      element("span", "pixiv-viewer-chip", aiStatuses[state.aiStatus] || "AI 状态未知")
    );
    tagsNode.replaceChildren();
    const tags = Array.isArray(state.tags) ? state.tags : [];
    if (tags.length) {
      for (const tag of tags) tagsNode.append(element("span", "pixiv-viewer-tag", String(tag)));
    } else {
      tagsNode.append(element("span", "pixiv-viewer-empty-tags", "暂无标签"));
    }
    pageStatus.textContent = `${state.pageIndex + 1} / ${state.pageCount}`;
    const position = state.pageIndices?.indexOf(state.pageIndex);
    previousButton.disabled = (position ?? state.pageIndex) <= 0;
    nextButton.disabled = (position ?? state.pageIndex) >= (state.pageIndices?.length ?? state.pageCount) - 1;
  }

  function changePage(delta) {
    if (!state) return;
    const next = state.pageIndices
      ? state.pageIndices[state.pageIndices.indexOf(state.pageIndex) + delta]
      : state.pageIndex + delta;
    if (!Number.isSafeInteger(next) || next < 0 || next >= state.pageCount) return;
    state.pageIndex = next;
    render();
    loadImage();
  }

  function closeViewer() {
    if (!dialog) return;
    stopImage();
    if (dialog.open) dialog.close();
    else state = null;
  }

  function open(input) {
    if (!input || typeof input !== "object") return false;
    const id = positiveID(input.id);
    const pageIndex = input.pageIndex;
    if (!id || !Number.isSafeInteger(pageIndex) || pageIndex < 0) return false;
    const rawCount = Number(input.pageCount);
    const hasPageCount = Number.isSafeInteger(rawCount) && rawCount > 0;
    const pageCount = hasPageCount ? rawCount : pageIndex + 1;
    if (pageIndex >= pageCount) return false;
    const pageIndices = !hasPageCount ? [pageIndex] : Array.isArray(input.pageIndices)
      ? [...new Set(input.pageIndices.filter((index) => Number.isSafeInteger(index) && index >= 0 && index < pageCount).concat(pageIndex))].sort((a, b) => a - b)
      : null;

    ensureDialog();
    stopImage();
    state = {
      id,
      artistId: positiveID(input.artistId),
      pageIndex,
      pageCount,
      pageIndices,
      title: String(input.title ?? ""),
      artistName: String(input.artistName ?? ""),
      rating: String(input.rating ?? "unknown"),
      aiStatus: String(input.aiStatus ?? "unknown"),
      tags: Array.isArray(input.tags) ? input.tags : []
    };
    render();
    if (!dialog.open) dialog.showModal();
    loadImage();
    readCollection();
    return true;
  }

  window.PixivCuratorViewer = Object.freeze({ open, close: closeViewer, configure: (api) => { collectionAPI = api; } });
})();
