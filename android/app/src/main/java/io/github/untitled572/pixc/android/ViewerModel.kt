package io.github.untitled572.pixc.android

import android.app.Application
import android.net.Uri
import android.provider.DocumentsContract
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.launch
import okhttp3.HttpUrl
import java.io.File
import java.util.UUID

internal data class DisplayedArtwork(
    val artwork: ArtworkPayload,
    val requestId: String = UUID.randomUUID().toString(),
    val activePageIndex: Int = artwork.pageIndex,
    val loadedPages: Map<Int, PageImage> = mapOf(artwork.pageIndex to artwork.initialPage),
    val votesByPage: Map<Int, Vote> = emptyMap(),
    val savedPages: Set<Int> = emptySet(),
    val bookmarked: Boolean = false
) {
    val activePage: PageImage get() = loadedPages[activePageIndex] ?: artwork.initialPage
    val activeVote: Vote? get() = votesByPage[activePageIndex]
    val activeSaved: Boolean get() = activePageIndex in savedPages
    val pageIndices: List<Int> get() = artwork.pageIndices
    val isMultiPage: Boolean get() = pageIndices.size > 1
    val activePosition: Int get() = pageIndices.indexOf(activePageIndex).coerceAtLeast(0)
    val canPrevPage: Boolean get() = activePosition > 0
    val canNextPage: Boolean get() = activePosition < pageIndices.lastIndex
    fun allFiles(): List<File> = loadedPages.values.map { it.cacheFile }
}

internal class ViewerModel(application: Application) : AndroidViewModel(application) {
    private val settings = ConnectionPreferences(application)
    private val resolver = application.contentResolver
    private val client = PixCClient()
    private val pictureFolder = File(application.cacheDir, "pixc-images")
    private var connection = runCatching { PixCConnection.parse(settings.address) }.getOrNull()
    private var token = settings.loadToken()

    var showSettings by mutableStateOf(connection == null)
        private set
    private var latest by mutableStateOf<DisplayedArtwork?>(null)
    private var previous by mutableStateOf<DisplayedArtwork?>(null)
    private var showingPrevious by mutableStateOf(false)
    val artwork: DisplayedArtwork? get() = if (showingPrevious) previous else latest
    var loading by mutableStateOf(false)
        private set
    var pageLoading by mutableStateOf(false)
        private set
    var loadingError by mutableStateOf<String?>(null)
        private set
    var saving by mutableStateOf(false)
        private set
    var voting by mutableStateOf(false)
        private set
    var bookmarking by mutableStateOf(false)
        private set
    var notice by mutableStateOf<String?>(null)
        private set

    var viewerOptions by mutableStateOf(settings.loadViewerOptions())
        private set
    var draftOptions by mutableStateOf(viewerOptions)
        private set
    var draftAddress by mutableStateOf(settings.address)
        private set
    var draftAuthEnabled by mutableStateOf(token.isNotEmpty())
        private set
    var draftToken by mutableStateOf(token)
        private set
    var testing by mutableStateOf(false)
        private set
    var connectionResult by mutableStateOf<List<String>>(emptyList())
        private set

    val configured: Boolean get() = connection != null
    val authEnabled: Boolean get() = token.isNotEmpty()
    val canShowPrevious: Boolean get() = !loading && !showingPrevious && previous != null

    private var direction: PictureDirection? = null
    private var loadJob: Job? = null
    private var pageJob: Job? = null
    private var loadGeneration = 0
    private var displayedScope: HttpUrl? = null
    private var activeLoad: ArtworkLoad? = null
    private var prefetched: ArtworkLoad? = null
    private var testJob: Job? = null
    private var voteJob: Job? = null
    private var bookmarkJob: Job? = null
    private var savingTree: Uri? = null
    private var selectedTree: Uri? = null

    init {
        viewModelScope.launch(Dispatchers.IO) {
            val cutoff = System.currentTimeMillis() - 24 * 60 * 60 * 1000L
            pictureFolder.listFiles()?.filter { it.isFile && it.lastModified() < cutoff }?.forEach { it.delete() }
        }
    }

    fun setDirection(newDirection: PictureDirection) {
        if (direction == newDirection) return
        val before = artworkRequest()?.url
        direction = newDirection
        if (!showSettings && before != artworkRequest()?.url) {
            cancelLoads()
            refresh()
        }
    }

    fun nextPicture() {
        if (loading) return
        pageJob?.cancel()
        pageLoading = false
        if (showingPrevious) showingPrevious = false else refresh()
    }

    fun previousPicture() {
        if (canShowPrevious) {
            pageJob?.cancel()
            pageLoading = false
            showingPrevious = true
        }
    }

    fun switchPage(delta: Int) {
        val shown = artwork ?: return
        val targetPos = shown.activePosition + delta
        if (targetPos !in shown.pageIndices.indices) return
        selectPage(shown.pageIndices[targetPos])
    }

    fun selectPage(targetPageIndex: Int) {
        val shown = artwork ?: return
        val server = connection ?: return
        if (targetPageIndex == shown.activePageIndex || targetPageIndex !in shown.pageIndices) return

        // Already cached in memory for this artwork -> instant switch
        if (shown.loadedPages.containsKey(targetPageIndex)) {
            pageJob?.cancel()
            pageLoading = false
            updateArtwork(shown.requestId) { it.copy(activePageIndex = targetPageIndex) }
            return
        }

        pageJob?.cancel()
        pageLoading = true
        val file = newPictureFile()
        val requestId = shown.requestId
        val illustId = shown.artwork.illustId
        pageJob = viewModelScope.launch {
            var retained = false
            try {
                val pageImage = client.getArtworkPage(server, illustId, targetPageIndex, file)
                val stillPresent = latest?.requestId == requestId || previous?.requestId == requestId
                if (stillPresent) {
                    updateArtwork(requestId) { current ->
                        current.copy(
                            activePageIndex = targetPageIndex,
                            loadedPages = current.loadedPages + (targetPageIndex to pageImage)
                        )
                    }
                    retained = true
                }
            } catch (error: CancellationException) {
                throw error
            } catch (error: Exception) {
                notice = error.userMessage("读取第 ${targetPageIndex + 1} 页失败")
            } finally {
                if (!retained) file.delete()
                pageLoading = false
            }
        }
    }

    fun refresh() {
        if (loading || showSettings) return
        val request = artworkRequest() ?: return
        val generation = ++loadGeneration
        pageJob?.cancel()
        pageLoading = false
        val prepared = prefetched
        prefetched = null
        val load = if (prepared?.url == request.url) prepared else {
            prepared?.discard()
            startLoad(request)
        }
        activeLoad = load
        loading = true
        loadingError = null
        loadJob = viewModelScope.launch {
            var retained = false
            try {
                val next = load.result.await().getOrThrow()
                val staleFiles = (latest?.allFiles().orEmpty() + previous?.allFiles().orEmpty())
                previous = latest?.takeIf { displayedScope == request.url }
                latest = DisplayedArtwork(next)
                displayedScope = request.url
                showingPrevious = false
                retained = true
                staleFiles.forEach(::removeUnusedFile)
                prefetchNext()
            } catch (error: CancellationException) {
                throw error
            } catch (error: Exception) {
                if (generation == loadGeneration) {
                    val message = error.userMessage("取图失败，请检查连接后重试")
                    if (artwork == null) loadingError = message else notice = message
                }
            } finally {
                if (!retained) load.discard()
                if (generation == loadGeneration) {
                    loading = false
                    activeLoad = null
                }
            }
        }
    }

    private fun artworkRequest(): ArtworkRequest? {
        val server = connection ?: return null
        val screen = direction ?: return null
        val orientation = viewerOptions.orientationFilter.resolve(screen)
        return ArtworkRequest(server, orientation)
    }

    private fun prefetchNext() {
        if (showSettings || prefetched != null) return
        val request = artworkRequest() ?: return
        prefetched = startLoad(request)
    }

    private fun startLoad(request: ArtworkRequest): ArtworkLoad {
        val file = newPictureFile()
        val result = viewModelScope.async {
            try {
                Result.success(client.getRandomArtwork(request.server, request.orientation, file))
            } catch (error: CancellationException) {
                file.delete()
                throw error
            } catch (error: Exception) {
                file.delete()
                Result.failure(error)
            }
        }
        return ArtworkLoad(request.url, file, result)
    }

    private fun cancelLoads() {
        loadGeneration++
        loadJob?.cancel()
        pageJob?.cancel()
        pageLoading = false
        activeLoad?.discard()
        prefetched?.discard()
        activeLoad = null
        prefetched = null
        loading = false
    }

    fun saveOriginal() {
        val shown = artwork ?: return
        val server = connection ?: return
        val targetPage = shown.activePageIndex
        if (saving || targetPage in shown.savedPages) return
        val tree = viewerOptions.saveTree
        val illustId = shown.artwork.illustId
        val reqId = shown.requestId
        saving = true
        savingTree = tree
        notice = "正在下载原图…"
        viewModelScope.launch {
            val tempOriginal = newPictureFile()
            try {
                val mime = client.downloadOriginal(server, illustId, targetPage, tempOriginal)
                saveOriginalFile(resolver, tempOriginal, mime, illustId, targetPage, tree)
                if (viewerOptions.saveTree == tree) {
                    updateArtwork(reqId) { it.copy(savedPages = it.savedPages + targetPage) }
                }
                notice = "原图已保存到 " + saveDirectoryLabel(tree)
            } catch (error: CancellationException) {
                throw error
            } catch (error: Exception) {
                val fallback = if (tree == null) "原图保存失败，请检查网络或存储空间"
                else "无法写入所选目录，请在设置中重新选择"
                notice = error.userMessage(fallback)
            } finally {
                tempOriginal.delete()
                saving = false
                savingTree = null
                releaseUnusedFolder(tree)
            }
        }
    }

    fun canVote(): Boolean = authEnabled && !voting && artwork != null

    fun vote(vote: Vote) {
        val shown = artwork ?: return
        val server = connection ?: return
        val currentToken = token
        if (!canVote()) return
        val targetPage = shown.activePageIndex
        val desired = vote.takeUnless { it == shown.activeVote }
        val reqId = shown.requestId
        val illustId = shown.artwork.illustId
        voting = true
        voteJob = viewModelScope.launch {
            try {
                val accepted = client.submitFeedback(server, currentToken, illustId, targetPage, desired)
                updateArtwork(reqId) { current ->
                    val nextMap = if (accepted == null) current.votesByPage - targetPage
                    else current.votesByPage + (targetPage to accepted)
                    current.copy(votesByPage = nextMap)
                }
            } catch (error: CancellationException) {
                throw error
            } catch (error: Exception) {
                notice = error.userMessage("反馈提交失败，请重试")
            } finally {
                voting = false
            }
        }
    }

    fun canBookmark(): Boolean = authEnabled && !bookmarking && artwork != null && artwork?.bookmarked == false

    fun bookmark() {
        val shown = artwork ?: return
        val server = connection ?: return
        val currentToken = token
        if (!canBookmark()) return
        val reqId = shown.requestId
        val illustId = shown.artwork.illustId
        bookmarking = true
        bookmarkJob = viewModelScope.launch {
            try {
                client.bookmarkArtwork(server, currentToken, illustId)
                updateArtwork(reqId) { it.copy(bookmarked = true) }
                notice = "已加入 Pixiv 红心收藏队列"
            } catch (error: CancellationException) {
                throw error
            } catch (error: Exception) {
                notice = error.userMessage("Pixiv 红心收藏失败，请重试")
            } finally {
                bookmarking = false
            }
        }
    }

    fun openSettings() {
        draftAddress = settings.address
        draftOptions = viewerOptions
        selectedTree = null
        draftAuthEnabled = authEnabled
        draftToken = token
        connectionResult = emptyList()
        showSettings = true
        cancelLoads()
    }

    private fun finishSettings() {
        clearTest()
        showSettings = false
        val request = artworkRequest() ?: return
        if (displayedScope != request.url) refresh() else prefetchNext()
    }

    fun updateAddress(address: String) {
        draftAddress = address
        clearTest()
    }

    fun updateSaveTree(tree: Uri?) {
        if (tree == null || (tree.scheme == "content" && DocumentsContract.isTreeUri(tree))) {
            selectedTree = tree
            draftOptions = draftOptions.copy(saveTree = tree)
        }
    }

    fun updateFillScreen(enabled: Boolean) {
        draftOptions = draftOptions.copy(fillScreen = enabled)
    }

    fun updateShowDetails(enabled: Boolean) {
        draftOptions = draftOptions.copy(showDetails = enabled)
    }

    fun updateOrientationFilter(filter: OrientationFilter) {
        draftOptions = draftOptions.copy(orientationFilter = filter)
        clearTest()
    }

    fun updateAuthEnabled(enabled: Boolean) {
        draftAuthEnabled = enabled
        clearTest()
    }

    fun updateToken(value: String) {
        draftToken = value
        clearTest()
    }

    fun testConnection() {
        val server = parseDraft() ?: return
        val checkingAuth = draftAuthEnabled
        val checkedToken = if (checkingAuth) draftToken.trim() else ""
        val testOrientation = draftOptions.orientationFilter.resolve(direction ?: PictureDirection.Portrait)
        clearTest()
        testing = true
        testJob = viewModelScope.launch {
            val file = newPictureFile()
            try {
                val results = mutableListOf<String>()
                try {
                    val sample = client.getRandomArtwork(server, testOrientation, file)
                    val pageInfo = if (sample.pageCount > 1) "（多图 ${sample.pageIndices.size} 页）" else ""
                    results.add("取图正常：PID ${sample.illustId}$pageInfo")
                } catch (error: CancellationException) {
                    throw error
                } catch (error: Exception) {
                    results.add(error.userMessage("取图失败，请检查网络和地址"))
                }
                if (checkedToken.isNotEmpty()) {
                    try {
                        client.checkToken(server, checkedToken)
                        results.add("管理 Token 有效（赞踩与 Pixiv 红心可用）")
                    } catch (error: CancellationException) {
                        throw error
                    } catch (error: Exception) {
                        results.add(error.userMessage("管理 Token 验证失败"))
                    }
                } else if (checkingAuth) {
                    results.add("填写管理 Token 后可测试赞踩与红心权限")
                }
                connectionResult = results
            } finally {
                file.delete()
            }
            testing = false
        }
    }

    fun applySettings() {
        if (connection == null && draftAddress.isBlank()) {
            finishSettings()
            return
        }
        val server = parseDraft()
        if (server == null) {
            notice = connectionResult.firstOrNull()
            return
        }
        val newToken = if (draftAuthEnabled) draftToken.trim() else ""
        if (draftAuthEnabled && newToken.isEmpty()) {
            clearTest()
            showSettingsError("请填写 Pixiv Curator 的管理 Token")
            return
        }
        val previousTree = viewerOptions.saveTree
        val nextTree = draftOptions.saveTree
        var acquiredPermission = false
        try {
            if (nextTree != null && (nextTree != previousTree || nextTree == selectedTree)) {
                if (resolver.persistedUriPermissions.none { it.uri == nextTree && it.isWritePermission }) {
                    resolver.takePersistableUriPermission(nextTree, folderPermissionFlags)
                    acquiredPermission = true
                }
            }
        } catch (_: SecurityException) {
            showSettingsError("无法授权所选目录，请重新选择")
            return
        }
        try {
            settings.save(server.enteredUrl.toString(), newToken, draftOptions)
        } catch (_: Exception) {
            if (acquiredPermission) releaseUnusedFolder(nextTree)
            showSettingsError("无法保存设置，请重试")
            return
        }
        val orientationChanged = viewerOptions.orientationFilter != draftOptions.orientationFilter
        viewerOptions = draftOptions
        if (orientationChanged) {
            clearArtworks()
            displayedScope = null
        }
        if (previousTree != nextTree) {
            latest = latest?.copy(savedPages = emptySet())
            previous = previous?.copy(savedPages = emptySet())
            releaseUnusedFolder(previousTree)
        }

        val addressChanged = connection?.enteredUrl != server.enteredUrl
        if (addressChanged || token != newToken) {
            voteJob?.cancel()
            bookmarkJob?.cancel()
        }
        connection = server
        token = newToken
        draftToken = newToken
        finishSettings()
    }

    private fun showSettingsError(message: String) {
        connectionResult = listOf(message)
        notice = message
    }

    fun dismissNotice(value: String?) {
        if (notice == value) notice = null
    }

    private fun parseDraft(): PixCConnection? = try {
        val server = PixCConnection.parse(draftAddress)
        client.validateAddress(server)
        server
    } catch (error: PixCException) {
        clearTest()
        connectionResult = listOf(error.userMessage("连接设置无效"))
        null
    }

    private fun clearTest() {
        testJob?.cancel()
        testing = false
        connectionResult = emptyList()
    }

    private fun releaseUnusedFolder(tree: Uri?) {
        if (tree == null || tree == viewerOptions.saveTree || tree == savingTree) return
        runCatching { resolver.releasePersistableUriPermission(tree, folderPermissionFlags) }
    }

    private fun updateArtwork(id: String, update: (DisplayedArtwork) -> DisplayedArtwork) {
        latest?.takeIf { it.requestId == id }?.let { latest = update(it) }
        previous?.takeIf { it.requestId == id }?.let { previous = update(it) }
    }

    private fun clearArtworks() {
        val files = latest?.allFiles().orEmpty() + previous?.allFiles().orEmpty()
        latest = null
        previous = null
        showingPrevious = false
        files.forEach(::removeUnusedFile)
    }

    private fun removeUnusedFile(file: File) {
        val activeFiles = latest?.allFiles().orEmpty() + previous?.allFiles().orEmpty()
        if (file !in activeFiles) file.delete()
    }

    private fun newPictureFile() = File(pictureFolder, UUID.randomUUID().toString())

    override fun onCleared() {
        cancelLoads()
        clearArtworks()
        super.onCleared()
    }

    private data class ArtworkRequest(val server: PixCConnection, val orientation: String) {
        val url: HttpUrl = server.nextRandom(orientation)
    }

    private class ArtworkLoad(val url: HttpUrl, val file: File, val result: Deferred<Result<ArtworkPayload>>) {
        fun discard() {
            result.invokeOnCompletion { file.delete() }
            result.cancel()
        }
    }
}
