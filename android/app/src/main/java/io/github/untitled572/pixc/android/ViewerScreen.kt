package io.github.untitled572.pixc.android

import android.text.format.Formatter
import androidx.activity.compose.BackHandler
import androidx.activity.compose.LocalActivity
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.spring
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.detectDragGestures
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.asPaddingValues
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsIgnoringVisibility
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsIgnoringVisibility
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.KeyboardArrowLeft
import androidx.compose.material.icons.automirrored.filled.KeyboardArrowRight
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.FilledIconToggleButton
import androidx.compose.material3.FilledTonalIconButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.input.pointer.util.VelocityTracker
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.onLongClick
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import java.util.Locale
import kotlin.math.abs

private val pixivHeartPink = Color(0xFFFF4D79)

private val viewerColors = darkColorScheme(
    primary = Color(0xFFA9C5DA),
    onPrimary = Color(0xFF203A4D),
    primaryContainer = Color(0xFF4A6B82),
    onPrimaryContainer = Color(0xFFEDF3F8),
    secondaryContainer = Color(0xFF34384D),
    onSecondaryContainer = Color(0xFFE2E3FB),
    surface = Color(0xFF242733),
    onSurface = Color(0xFFEEEFF8),
    onSurfaceVariant = Color(0xFFC1C5D7),
    surfaceContainerHighest = Color(0xFF363A4C)
)

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun ViewerScreen(model: ViewerModel) {
    var expanded by rememberSaveable { mutableStateOf(true) }
    var dragProgress by remember { mutableStateOf<Float?>(null) }
    val shown = model.artwork
    val toolsVisible = expanded || shown == null
    val animation = remember { Animatable(if (expanded) 1f else 0f).apply { updateBounds(0f, 1f) } }
    val scope = rememberCoroutineScope()
    var settling by remember { mutableStateOf<Job?>(null) }

    fun settle(open: Boolean, velocity: Float = 0f) {
        expanded = open
        settling?.cancel()
        settling = scope.launch {
            dragProgress?.let { animation.snapTo(it) }
            dragProgress = null
            animation.animateTo(
                if (open) 1f else 0f,
                animationSpec = spring(dampingRatio = 1f, stiffness = 500f),
                initialVelocity = velocity
            )
        }
    }

    val showTools = { settle(true) }
    val hideTools = { settle(false) }
    val reveal = { if (model.artwork == null) 1f else dragProgress ?: animation.value }
    val settledOpen by remember { derivedStateOf { reveal() >= 0.98f } }
    val panelVisible by remember { derivedStateOf { reveal() > 0.08f } }
    BackHandler(enabled = !toolsVisible, onBack = showTools)

    MaterialTheme(colorScheme = viewerColors) {
        BoxWithConstraints(
            Modifier.fillMaxSize()
                .background(Color(0xFF14161D))
                .semantics {
                    customActions = buildList {
                        if (shown != null) {
                            add(CustomAccessibilityAction(if (toolsVisible) "收起工具栏" else "显示工具栏") {
                                if (toolsVisible) hideTools() else showTools()
                                true
                            })
                        }
                        if (model.configured && !model.loading) add(CustomAccessibilityAction("下一张") {
                            model.nextPicture()
                            true
                        })
                        if (model.canShowPrevious) add(CustomAccessibilityAction("上一张") {
                            model.previousPicture()
                            true
                        })
                    }
                }
        ) {
            val landscape = maxWidth > maxHeight
            val scale = when {
                !model.viewerOptions.fillScreen -> ContentScale.Fit
                landscape -> ContentScale.FillHeight
                else -> ContentScale.Crop
            }
            val navigationInsets = WindowInsets.navigationBarsIgnoringVisibility.union(WindowInsets.displayCutout)
            val stableInsets = if (landscape) navigationInsets
            else navigationInsets.union(WindowInsets.statusBarsIgnoringVisibility)
            val panelInsets = navigationInsets.only(WindowInsetsSides.Bottom + WindowInsetsSides.Horizontal)
            ViewerSystemBars(visible = toolsVisible && settledOpen, landscape = landscape)

            Box(
                Modifier.fillMaxSize().viewerSwipes(
                    landscape = landscape,
                    canDragPanel = shown != null,
                    currentReveal = reveal,
                    dragPanel = {
                        settling?.cancel()
                        dragProgress = it
                    },
                    settlePanel = { open, velocity -> settle(open ?: expanded, velocity) },
                    next = model::nextPicture,
                    previous = model::previousPicture
                )
            ) {
                ViewerLayout(
                    landscape = landscape,
                    hasDetails = model.viewerOptions.showDetails && shown != null,
                    stableInsets = stableInsets,
                    reveal = reveal,
                    image = { ImageStage(model, Modifier.fillMaxSize(), scale, toolsVisible, showTools) },
                    panel = { ViewerPanel(model, landscape, panelInsets.asPaddingValues()) },
                    modifier = Modifier.fillMaxSize()
                )
                if (shown != null && shown.isMultiPage && !panelVisible) {
                    FloatingPagePill(
                        shown = shown,
                        loading = model.pageLoading,
                        onPrev = { model.switchPage(-1) },
                        onNext = { model.switchPage(1) },
                        modifier = Modifier.align(Alignment.TopEnd)
                            .windowInsetsPadding(WindowInsets.displayCutout.only(WindowInsetsSides.Top + WindowInsetsSides.End))
                            .padding(14.dp)
                    )
                }
                if ((model.loading || model.pageLoading) && !panelVisible) {
                    LoadingRing(
                        Modifier.align(Alignment.BottomStart)
                            .windowInsetsPadding(WindowInsets.displayCutout.only(WindowInsetsSides.Start + WindowInsetsSides.Bottom))
                            .padding(18.dp).size(25.dp)
                    )
                }
            }
        }
    }
}

@Composable
private fun FloatingPagePill(
    shown: DisplayedArtwork,
    loading: Boolean,
    onPrev: () -> Unit,
    onNext: () -> Unit,
    modifier: Modifier = Modifier
) {
    Surface(
        modifier = modifier,
        shape = RoundedCornerShape(20.dp),
        color = Color(0xAA1A1D27),
        contentColor = Color(0xFFEEEFF8)
    ) {
        Row(
            Modifier.padding(horizontal = 4.dp, vertical = 2.dp),
            verticalAlignment = Alignment.CenterVertically
        ) {
            IconButton(
                onClick = onPrev,
                enabled = shown.canPrevPage && !loading,
                modifier = Modifier.size(32.dp)
            ) {
                Icon(Icons.AutoMirrored.Filled.KeyboardArrowLeft, contentDescription = "上一页", modifier = Modifier.size(20.dp))
            }
            Text(
                "${shown.activePosition + 1} / ${shown.pageIndices.size}",
                style = MaterialTheme.typography.labelMedium,
                modifier = Modifier.padding(horizontal = 4.dp)
            )
            IconButton(
                onClick = onNext,
                enabled = shown.canNextPage && !loading,
                modifier = Modifier.size(32.dp)
            ) {
                Icon(Icons.AutoMirrored.Filled.KeyboardArrowRight, contentDescription = "下一页", modifier = Modifier.size(20.dp))
            }
        }
    }
}

@Composable
private fun ViewerSystemBars(visible: Boolean, landscape: Boolean) {
    val window = LocalActivity.current?.window ?: return
    val controller = remember(window) { WindowCompat.getInsetsController(window, window.decorView) }
    DisposableEffect(controller) {
        val previousBehavior = controller.systemBarsBehavior
        val previousStatus = controller.isAppearanceLightStatusBars
        val previousNav = controller.isAppearanceLightNavigationBars
        controller.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
        controller.isAppearanceLightStatusBars = false
        controller.isAppearanceLightNavigationBars = false
        onDispose {
            controller.show(WindowInsetsCompat.Type.systemBars())
            controller.systemBarsBehavior = previousBehavior
            controller.isAppearanceLightStatusBars = previousStatus
            controller.isAppearanceLightNavigationBars = previousNav
        }
    }
    LaunchedEffect(controller, visible, landscape) {
        if (visible) controller.show(WindowInsetsCompat.Type.navigationBars())
        else controller.hide(WindowInsetsCompat.Type.navigationBars())
        if (visible && !landscape) controller.show(WindowInsetsCompat.Type.statusBars())
        else controller.hide(WindowInsetsCompat.Type.statusBars())
    }
}

@Composable
private fun ImageStage(
    model: ViewerModel,
    modifier: Modifier,
    contentScale: ContentScale,
    toolsVisible: Boolean,
    showTools: () -> Unit
) {
    val shown = model.artwork
    val saveEnabled = shown != null && !shown.activeSaved && !model.saving
    val haptic = LocalHapticFeedback.current
    Box(modifier.clipToBounds(), contentAlignment = Alignment.Center) {
        when {
            shown != null -> {
                val pageImage = shown.activePage
                val bitmap = remember(pageImage.bitmap) { pageImage.bitmap.asImageBitmap() }
                Image(
                    bitmap = bitmap,
                    contentDescription = "当前图片",
                    modifier = Modifier.fillMaxSize()
                        .pointerInput(shown.requestId, shown.activePageIndex, saveEnabled, toolsVisible, showTools) {
                            detectTapGestures(
                                onLongPress = if (saveEnabled) {
                                    {
                                        haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                                        model.saveOriginal()
                                    }
                                } else null,
                                onTap = if (toolsVisible) null else { { showTools() } }
                            )
                        }
                        .semantics {
                            if (saveEnabled) onLongClick(label = "下载原图") { model.saveOriginal(); true }
                            if (!toolsVisible) onClick(label = "显示工具栏") { showTools(); true }
                        },
                    contentScale = contentScale
                )
                if (model.pageLoading) {
                    Surface(
                        shape = RoundedCornerShape(16.dp),
                        color = Color(0x9914161D)
                    ) {
                        CircularProgressIndicator(
                            Modifier.padding(14.dp).size(26.dp),
                            strokeWidth = 2.5.dp
                        )
                    }
                }
            }
            model.loading -> Unit
            else -> {
                Column(
                    Modifier.padding(16.dp).widthIn(max = 320.dp).verticalScroll(rememberScrollState()),
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.spacedBy(8.dp)
                ) {
                    Text(
                        model.loadingError ?: "连接 Pixiv Curator 后开始看图",
                        textAlign = TextAlign.Center,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                    if (model.configured) {
                        OutlinedButton(onClick = model::refresh) { Text("重试") }
                    } else {
                        OutlinedButton(onClick = model::openSettings) { Text("连接服务器") }
                    }
                }
            }
        }
    }
}

@Composable
private fun ViewerPanel(model: ViewerModel, landscape: Boolean, panelInsets: PaddingValues) {
    val shown = model.artwork
    val details = shown?.takeIf { model.viewerOptions.showDetails }
    Surface(color = MaterialTheme.colorScheme.surface, contentColor = MaterialTheme.colorScheme.onSurface) {
        if (landscape) {
            BoxWithConstraints(Modifier.fillMaxSize()) {
                val floor = (maxHeight * 0.08f).coerceAtMost(24.dp)
                Row(Modifier.fillMaxSize()) {
                    if (details != null) {
                        Column(
                            Modifier.weight(1f).align(Alignment.Bottom).padding(bottom = floor),
                            verticalArrangement = Arrangement.spacedBy(6.dp)
                        ) {
                            if (details.isMultiPage) {
                                MultiPageBar(details, model.pageLoading, { model.switchPage(-1) }, { model.switchPage(1) })
                            }
                            ArtworkInformation(details, Modifier.fillMaxWidth(), landscape = true)
                        }
                    }
                    Column(
                        Modifier.width(56.dp)
                            .align(if (details == null) Alignment.CenterVertically else Alignment.Bottom)
                            .padding(bottom = if (details == null) 0.dp else floor)
                            .verticalScroll(rememberScrollState()),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(4.dp)
                    ) {
                        if (details == null && shown != null && shown.isMultiPage) {
                            CompactLandscapePager(shown, model.pageLoading, { model.switchPage(-1) }, { model.switchPage(1) })
                        }
                        ViewerActions(model)
                    }
                }
            }
        } else {
            Column(
                Modifier.padding(panelInsets),
                horizontalAlignment = Alignment.CenterHorizontally
            ) {
                if (shown != null && shown.isMultiPage) {
                    MultiPageBar(
                        shown = shown,
                        loading = model.pageLoading,
                        onPrev = { model.switchPage(-1) },
                        onNext = { model.switchPage(1) },
                        modifier = Modifier.widthIn(max = 480.dp).fillMaxWidth().padding(top = 6.dp, start = 12.dp, end = 12.dp)
                    )
                }
                if (details != null) {
                    ArtworkInformation(details, Modifier.widthIn(max = 680.dp).fillMaxWidth(), landscape = false)
                }
                Row(
                    Modifier.widthIn(max = 520.dp).fillMaxWidth().heightIn(min = 54.dp),
                    horizontalArrangement = Arrangement.SpaceEvenly,
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    ViewerActions(model)
                }
            }
        }
    }
}

@Composable
private fun MultiPageBar(
    shown: DisplayedArtwork,
    loading: Boolean,
    onPrev: () -> Unit,
    onNext: () -> Unit,
    modifier: Modifier = Modifier
) {
    Surface(
        modifier = modifier,
        shape = RoundedCornerShape(14.dp),
        color = MaterialTheme.colorScheme.surfaceContainerHighest
    ) {
        Row(
            Modifier.fillMaxWidth().padding(horizontal = 6.dp, vertical = 2.dp),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            IconButton(onClick = onPrev, enabled = shown.canPrevPage && !loading, modifier = Modifier.size(36.dp)) {
                Icon(Icons.AutoMirrored.Filled.KeyboardArrowLeft, contentDescription = "上一页")
            }
            Text(
                "多图  第 ${shown.activePosition + 1} / ${shown.pageIndices.size} 页 (P${shown.activePageIndex + 1})",
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.onSurface
            )
            IconButton(onClick = onNext, enabled = shown.canNextPage && !loading, modifier = Modifier.size(36.dp)) {
                Icon(Icons.AutoMirrored.Filled.KeyboardArrowRight, contentDescription = "下一页")
            }
        }
    }
}

@Composable
private fun CompactLandscapePager(
    shown: DisplayedArtwork,
    loading: Boolean,
    onPrev: () -> Unit,
    onNext: () -> Unit
) {
    Column(horizontalAlignment = Alignment.CenterHorizontally) {
        IconButton(onClick = onPrev, enabled = shown.canPrevPage && !loading, modifier = Modifier.size(34.dp)) {
            Icon(Icons.AutoMirrored.Filled.KeyboardArrowLeft, contentDescription = "上一页")
        }
        Text("${shown.activePosition + 1}/${shown.pageIndices.size}", style = MaterialTheme.typography.labelSmall)
        IconButton(onClick = onNext, enabled = shown.canNextPage && !loading, modifier = Modifier.size(34.dp)) {
            Icon(Icons.AutoMirrored.Filled.KeyboardArrowRight, contentDescription = "下一页")
        }
    }
}

@Composable
private fun ArtworkInformation(shown: DisplayedArtwork, modifier: Modifier, landscape: Boolean) {
    val art = shown.artwork
    val page = shown.activePage
    val context = LocalContext.current
    val size = Formatter.formatShortFileSize(context, page.bytes)
    val format = page.mimeType.substringAfter('/').uppercase(Locale.ROOT)
    val dimensions = "${page.width} × ${page.height}"
    Column(
        modifier.padding(start = if (landscape) 9.dp else 14.dp, end = if (landscape) 2.dp else 10.dp, top = 6.dp, bottom = 5.dp),
        horizontalAlignment = Alignment.Start,
        verticalArrangement = Arrangement.spacedBy(3.dp)
    ) {
        Text(
            art.title ?: "作品 ${art.illustId}",
            style = MaterialTheme.typography.labelLarge,
            maxLines = if (landscape) 2 else 1,
            overflow = TextOverflow.Ellipsis
        )
        art.artistName?.let { name -> DetailLine("作者  $name (UID ${art.artistId})", if (landscape) 2 else 1) }
        val pageLabel = if (shown.isMultiPage) "P${shown.activePageIndex + 1}/${art.pageCount}" else "单图"
        if (landscape) {
            DetailLine("PID ${art.illustId} · $pageLabel", 1)
            DetailLine("大图 $dimensions · $format · $size", 1)
            DetailLine("HTTP ${art.responseCode} · ${page.elapsedMillis} ms", 1)
        } else {
            DetailLine("PID ${art.illustId} · $pageLabel · 大图 $dimensions · $format · $size · ${page.elapsedMillis} ms", 1)
        }
    }
}

@Composable
private fun DetailLine(value: String, maxLines: Int) {
    Text(
        value,
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        maxLines = maxLines,
        overflow = TextOverflow.Ellipsis
    )
}

@Composable
private fun ViewerActions(model: ViewerModel) {
    val shown = model.artwork
    Box(Modifier.size(48.dp), contentAlignment = Alignment.Center) {
        FilledIconButton(onClick = model::nextPicture, enabled = model.configured && !model.loading) {
            Icon(Icons.Filled.Refresh, contentDescription = "下一张")
        }
        if (model.loading) LoadingRing(Modifier.size(47.dp))
    }
    Box(Modifier.size(48.dp), contentAlignment = Alignment.Center) {
        FilledTonalIconButton(
            onClick = model::saveOriginal,
            enabled = shown != null && !shown.activeSaved && !model.saving
        ) {
            if (shown?.activeSaved == true) {
                Icon(Icons.Filled.Check, contentDescription = "原图已保存")
            } else {
                Icon(painterResource(R.drawable.ic_download), contentDescription = "下载原图")
            }
        }
        if (model.saving) LoadingRing(Modifier.size(46.dp))
    }
    if (model.authEnabled) {
        HeartButton(model, shown)
        VoteButton(model, shown, Vote.Like, R.drawable.ic_thumb_up, "点赞")
        VoteButton(model, shown, Vote.Dislike, R.drawable.ic_thumb_down, "点踩")
    }
    IconButton(onClick = model::openSettings) {
        Icon(Icons.Filled.Settings, contentDescription = "设置")
    }
}

@Composable
private fun HeartButton(model: ViewerModel, shown: DisplayedArtwork?) {
    val bookmarked = shown?.bookmarked == true
    FilledIconToggleButton(
        checked = bookmarked,
        onCheckedChange = { model.bookmark() },
        enabled = model.canBookmark(),
        modifier = Modifier.semantics { if (bookmarked) stateDescription = "已红心收藏" },
        colors = IconButtonDefaults.filledIconToggleButtonColors(
            containerColor = MaterialTheme.colorScheme.surfaceContainerHighest,
            contentColor = MaterialTheme.colorScheme.onSurfaceVariant,
            checkedContainerColor = pixivHeartPink.copy(alpha = 0.22f),
            checkedContentColor = pixivHeartPink,
            disabledContainerColor = if (bookmarked) pixivHeartPink.copy(alpha = 0.22f)
                else MaterialTheme.colorScheme.onSurface.copy(alpha = 0.10f),
            disabledContentColor = if (bookmarked) pixivHeartPink
                else MaterialTheme.colorScheme.onSurface.copy(alpha = 0.38f)
        )
    ) {
        Icon(
            painterResource(if (bookmarked) R.drawable.ic_heart else R.drawable.ic_heart_outline),
            contentDescription = if (bookmarked) "已加入 Pixiv 红心" else "Pixiv 红心收藏"
        )
    }
}

@Composable
private fun VoteButton(model: ViewerModel, shown: DisplayedArtwork?, vote: Vote, icon: Int, label: String) {
    val selected = shown?.activeVote == vote
    FilledIconToggleButton(
        checked = selected,
        onCheckedChange = { model.vote(vote) },
        enabled = model.canVote(),
        modifier = Modifier.semantics { if (selected) stateDescription = "已反馈" },
        colors = IconButtonDefaults.filledIconToggleButtonColors(
            containerColor = MaterialTheme.colorScheme.surfaceContainerHighest,
            contentColor = MaterialTheme.colorScheme.onSurfaceVariant,
            disabledContainerColor = if (selected) MaterialTheme.colorScheme.primaryContainer
                else MaterialTheme.colorScheme.onSurface.copy(alpha = 0.10f),
            disabledContentColor = if (selected) MaterialTheme.colorScheme.onPrimaryContainer
                else MaterialTheme.colorScheme.onSurface.copy(alpha = 0.38f)
        )
    ) {
        Icon(painterResource(icon), contentDescription = if (selected) "取消$label" else label)
    }
}

@Composable
private fun LoadingRing(modifier: Modifier) {
    CircularProgressIndicator(modifier.semantics { contentDescription = "正在加载" }, strokeWidth = 2.dp)
}

@Composable
private fun Modifier.viewerSwipes(
    landscape: Boolean,
    canDragPanel: Boolean,
    currentReveal: () -> Float,
    dragPanel: (Float) -> Unit,
    settlePanel: (Boolean?, Float) -> Unit,
    next: () -> Unit,
    previous: () -> Unit
): Modifier {
    val current by rememberUpdatedState(currentReveal)
    val dragging by rememberUpdatedState(dragPanel)
    val finish by rememberUpdatedState(settlePanel)
    val goNext by rememberUpdatedState(next)
    val goBack by rememberUpdatedState(previous)
    return pointerInput(landscape, canDragPanel) {
        val threshold = 42.dp.toPx()
        val travel = if (landscape) 220.dp.toPx() else 150.dp.toPx()
        val direction = if (landscape) 1 else -1
        var distance = Offset.Zero
        var start = 0f
        var vertical: Boolean? = null
        val velocity = VelocityTracker()
        detectDragGestures(
            onDragStart = {
                velocity.resetTracking()
                distance = Offset.Zero
                vertical = null
                start = current()
            },
            onDrag = { change, amount ->
                distance += amount
                if (vertical == null && distance != Offset.Zero) vertical = abs(distance.y) > abs(distance.x)
                if (vertical == true && canDragPanel) {
                    velocity.addPosition(change.uptimeMillis, change.position)
                    dragging((start + direction * distance.y / travel).coerceIn(0f, 1f))
                }
            },
            onDragCancel = { if (vertical == true && canDragPanel) finish(null, 0f) },
            onDragEnd = {
                if (vertical == true && canDragPanel) {
                    val opening = if (abs(distance.y) > threshold) direction * distance.y > 0f else null
                    val speed = (direction * velocity.calculateVelocity().y / travel).coerceIn(-5f, 5f)
                    finish(opening, speed)
                } else if (vertical == false) {
                    if (distance.x < -threshold) goNext()
                    else if (distance.x > threshold) goBack()
                }
            }
        )
    }
}
