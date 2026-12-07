package persona.feature.chat

import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeLeft
import androidx.compose.ui.test.swipeRight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.height
import androidx.compose.ui.unit.width
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.mikepenz.markdown.model.State
import com.mikepenz.markdown.model.parseMarkdown
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionDirectory
import persona.core.contracts.api.SessionFileContent
import persona.core.contracts.api.SessionFiles
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitLog
import persona.core.contracts.api.SessionGitShow
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.SessionPathStat
import persona.core.contracts.api.SessionPathStats
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FileThumbnails
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.ViewerImage
import persona.feature.chat.media.ChatImageViewer
import java.io.ByteArrayOutputStream
import java.io.File
import java.nio.file.Files
import java.util.Base64

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w400dp-h1000dp-xhdpi")
class BacktickImageGalleryTest {
    @get:Rule val rule = createComposeRule()

    private lateinit var tempDir: File
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    @Before
    fun setUp() {
        LocalMarkdownImages.clearCaches()
        FileThumbnails.clear()
        tempDir = Files.createTempDirectory("persona-backtick-gallery-test").toFile()
    }

    @After
    fun tearDown() {
        scope.cancel()
        LocalMarkdownImages.clearCaches()
        FileThumbnails.clear()
        tempDir.deleteRecursively()
    }

    @Test fun anUnchangedCompiledPictureFenceUsesTheUpdatedGalleryGroup() {
        val first = "![First](https://example.com/first.png)"
        val both = "$first ![Second](https://example.com/second.png)"
        val before = checkNotNull(ReplyImageDocument.parse(first))
        val after = checkNotNull(ReplyImageDocument.parse(both))
        assertEquals(before.markdown, after.markdown)
        val gallery = displayOnlyGallery(before)
        val document = parseMarkdown(before.markdown) as State.Success
        val block = compileChatMarkdownBlocks(document.node.children, document.content, document.referenceLinkHandler).single()
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief) {
                CompositionLocalProvider(LocalReplyGallery provides gallery) { DrawChatMarkdownBlock(block, "reply") }
            }
        }
        rule.onNodeWithContentDescription("First").assertExists()
        rule.onNodeWithContentDescription("Second").assertDoesNotExist()

        rule.runOnIdle { gallery.update(after, null) }
        rule.onNodeWithContentDescription("First").assertExists()
        rule.onNodeWithContentDescription("Second").assertExists()
    }

    @Test fun aLiteralFenceInTheNewTailDoesNotResolveToThePreviousGallery() {
        val first = "![First](https://example.com/first.png)"
        val before = checkNotNull(ReplyImageDocument.parse(first))
        val gallery = displayOnlyGallery(before)
        val ordinaryTail = "\n\nA new paragraph."
        assertEquals(before.markdown + ordinaryTail, gallery.markdownFor(first + ordinaryTail))
        val literal = "~~~persona-reply-images\n0\n~~~"
        val appended = "$first\n\n$literal"

        // The previous marker is temporarily reserved until the scan has assigned a collision-free marker.
        assertEquals(before.markdown, gallery.markdownFor(appended))
        val after = checkNotNull(ReplyImageDocument.parse(appended))
        gallery.update(after, null)
        assertTrue(gallery.markdownFor(appended).contains(literal))
        assertNull(after.picturesIn(literal))
    }

    private fun displayOnlyGallery(document: ReplyImageDocument): ReplyGallery =
        ReplyGallery(document, source = null, localImages = null, paths = null, throughHub = false, ownReply = false,
            allowed = mutableMapOf(), open = { _, _ -> })

    @Test
    fun extractsBacktickImagePathsAcrossFormatsAndRejectsInvalidForms() {
        assertEquals("/tmp/a.png", LocalMarkdownPath.codeSpanImagePath("/tmp/a.png"))
        assertEquals("/path/to/photo.jpg", LocalMarkdownPath.codeSpanImagePath("/path/to/photo.jpg"))
        assertEquals("/path/to/photo.JPEG", LocalMarkdownPath.codeSpanImagePath("/path/to/photo.JPEG"))
        assertEquals("/path/to/anim.webp", LocalMarkdownPath.codeSpanImagePath("/path/to/anim.webp"))
        assertEquals("/path/to/loop.gif", LocalMarkdownPath.codeSpanImagePath("/path/to/loop.gif"))
        assertEquals("/path/to/iphone.heic", LocalMarkdownPath.codeSpanImagePath("/path/to/iphone.heic"))
        assertEquals("~/截图/首页 1.png", LocalMarkdownPath.codeSpanImagePath("~/截图/首页 1.png"))
        assertEquals("charts/result.png", LocalMarkdownPath.codeSpanImagePath("charts/result.png"))
        assertEquals("./out/demo.gif", LocalMarkdownPath.codeSpanImagePath("./out/demo.gif"))
        assertEquals("../shots/fig.heif", LocalMarkdownPath.codeSpanImagePath("../shots/fig.heif"))
        assertEquals("C:/Users/me/pic.png", LocalMarkdownPath.codeSpanImagePath("C:/Users/me/pic.png"))
        assertEquals("C:\\Users\\me\\pic.gif", LocalMarkdownPath.codeSpanImagePath("C:\\Users\\me\\pic.gif"))

        val rejected = listOf(
            "",
            "logo.png",
            "/rootonly.png",
            "open /tmp/a.png",
            "python3 render.py out/a.png",
            "-o out/a.png",
            "/tmp/*.png",
            "/tmp/a?.png",
            "https://example.com/a.png",
            "file:///tmp/a.png",
            "data:image/png;base64,AAAA",
            "/api/v1/machines/m1/file/a.png",
            "/tmp/a.png:12",
            "./charts/a.png#L8",
            "src/Main.kt",
            "/tmp/report.pdf",
            "/tmp/folder.png/",
        )
        for (input in rejected) {
            assertNull("Expected rejection for $input", LocalMarkdownPath.codeSpanImagePath(input))
        }
    }

    @Test
    fun deduplicatesBacktickPathsAgainstMarkdownImagesInBothOrdersAndAcrossRelativePaths() {
        // Case 1: Markdown image first, then matching relative backtick + new backtick GIF + repeated backtick
        val mdFirst = """
            ![架构预览](/work/repo/charts/arch.png)

            原图位于 `charts/arch.png`，动图位于 `./charts/demo.gif`（备份引用 `/work/repo/charts/demo.gif`），说明见 `docs/README.md`。
        """.trimIndent()
        val doc1 = checkNotNull(ReplyImageDocument.parse(mdFirst, allowLocal = true, cwd = "/work/repo"))
        assertEquals(2, doc1.pictures.size)
        assertEquals("/work/repo/charts/arch.png", doc1.pictures[0].localPath)
        assertEquals("架构预览", doc1.pictures[0].alt)
        assertFalse(doc1.pictures[0].fromCodeSpan)
        assertEquals("./charts/demo.gif", doc1.pictures[1].localPath)
        assertTrue(doc1.pictures[1].fromCodeSpan)
        assertEquals(listOf(0), doc1.groupIndices("~~~persona-reply-images\n0\n~~~"))
        assertEquals(listOf(1), doc1.groupIndices("~~~persona-reply-images\n1\n~~~"))

        // Case 2: Backtick mention BEFORE explicit Markdown image of the same file
        val backtickFirst = """
            生成了 `/work/repo/charts/arch.png` 和 `/work/repo/charts/second.webp`：

            ![最终架构](/work/repo/charts/arch.png)
        """.trimIndent()
        val doc2 = checkNotNull(ReplyImageDocument.parse(backtickFirst, allowLocal = true, cwd = "/work/repo"))
        assertEquals(2, doc2.pictures.size)
        // Appearance order is preserved: arch.png (0) then second.webp (1), and arch.png renders once at its Markdown block.
        assertEquals("/work/repo/charts/arch.png", doc2.pictures[0].localPath)
        assertEquals("最终架构", doc2.pictures[0].alt)
        assertEquals("/work/repo/charts/second.webp", doc2.pictures[1].localPath)
        assertEquals(listOf(1), doc2.groupIndices("~~~persona-reply-images\n0\n~~~"))
        assertEquals(listOf(0), doc2.groupIndices("~~~persona-reply-images\n1\n~~~"))
    }

    @Test
    fun singleAndFourBacktickImagesUseCompactHorizontalStripWhileMarkdownImagesKeepTraditionalLayout() {
        val payloads = mapOf(
            "/work/repo/shots/tall-single.png" to solidPng(120, 360, Color.rgb(60, 120, 210)),
            "/work/repo/shots/md-tall.png" to solidPng(120, 360, Color.rgb(180, 90, 70)),
            "/work/repo/shots/s1.png" to solidPng(160, 120, Color.rgb(40, 110, 180)),
            "/work/repo/shots/s2.png" to solidPng(160, 120, Color.rgb(60, 150, 90)),
            "/work/repo/shots/s3.png" to solidPng(160, 120, Color.rgb(190, 130, 50)),
            "/work/repo/shots/s4.png" to solidPng(160, 120, Color.rgb(150, 70, 160)),
        )
        val localImages = LocalMarkdownImages(fakeFiles(payloads), hubScope = "hub-four", machineId = "mac-1", cwd = "/work/repo", cacheDir = tempDir)
        var viewerRequest: ViewerRequest? = null
        val actions = ChatRowActions(
            session = SessionKey("mac-1", "s-four"),
            fullText = { "" },
            openPath = { _, _ -> },
            paths = null,
            photos = null,
            pictures = { emptyList() },
            openImages = { imgs, idx -> viewerRequest = ViewerRequest(imgs, idx) },
            menu = null,
            retryLineId = null,
            onRetry = {},
            localImages = localImages,
        )
        // Single backtick image, 4-image backtick list, and traditional Markdown ![alt](path) in the same message
        val text = """
            单张反引号截图：`/work/repo/shots/tall-single.png`

            四张对比截图：
            - `/work/repo/shots/s1.png`
            - `/work/repo/shots/s2.png`
            - `/work/repo/shots/s3.png`
            - `/work/repo/shots/s4.png`

            ![传统大图](/work/repo/shots/md-tall.png)
        """.trimIndent()

        // Narrow phone / foldable outer-screen width (340dp -> 308dp inner width) where 4 * 80dp + 3 * 8dp = 344dp overflows right
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalChatRowActions provides actions) {
                    Column(Modifier.width(340.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                        MessageContent(Item("m-four", role = "assistant", kind = "text", text = text), user = false)
                    }
                }
            }
        }

        awaitReadyPicture("tall-single.png")
        (1..4).forEach { awaitReadyPicture("s$it.png") }
        awaitReadyPicture("传统大图")

        // 1) Single backtick image stays compact 80dp x 80dp instead of stretching to 240dp height
        val singleBounds = rule.onNodeWithContentDescription("tall-single.png").getUnclippedBoundsInRoot()
        assertEquals(Tokens.Size.box80.value, singleBounds.width.value, 0.5f)
        assertEquals(Tokens.Size.box80.value, singleBounds.height.value, 0.5f)

        // 2) Traditional non-backtick Markdown image preserves ReplyImageLayout (height == 240dp)
        val mdBounds = rule.onNodeWithContentDescription("传统大图").getUnclippedBoundsInRoot()
        assertEquals(ReplyImageLayout.height, mdBounds.height.value, 0.5f)

        // 3) Four backtick images sit in ONE compact 80dp-high horizontal row (never 2x2!)
        val strips = rule.onAllNodesWithTag(BACKTICK_IMAGE_STRIP_TAG)
        assertEquals(2, strips.fetchSemanticsNodes().size)
        val fourStripBounds = strips[1].getUnclippedBoundsInRoot()
        assertEquals(Tokens.Size.box80.value, fourStripBounds.height.value, 0.5f)

        val fourBounds = (1..4).map { rule.onNodeWithContentDescription("s$it.png").getUnclippedBoundsInRoot() }
        val rowTop = fourBounds.first().top.value
        for ((idx, b) in fourBounds.withIndex()) {
            assertEquals("Tile s${idx + 1} must stay on the single row", rowTop, b.top.value, 0.5f)
            assertEquals(Tokens.Size.box80.value, b.width.value, 0.5f)
            assertEquals(Tokens.Size.box80.value, b.height.value, 0.5f)
            if (idx > 0) assertTrue("Tiles must advance left-to-right", b.left > fourBounds[idx - 1].left)
        }

        // 4) Horizontal swipe reveals the 4th thumbnail on narrow width, and tapping opens all 6 message images at index 4
        strips[1].performTouchInput { swipeLeft() }
        rule.waitForIdle()
        rule.onNodeWithContentDescription("s4.png").performScrollTo().performClick()
        rule.waitForIdle()
        val opened = checkNotNull(viewerRequest)
        assertEquals(
            listOf("tall-single.png", "s1.png", "s2.png", "s3.png", "s4.png", "传统大图"),
            opened.images.map(ViewerImage::description),
        )
        assertEquals(4, opened.index)
    }

    @Test
    fun sevenBacktickImagesRenderFullHorizontalStripWithoutPlusTruncationAndRoutePathLinks() {
        val payloads = (1..7).associate { i ->
            "/work/repo/grid/$i.png" to solidPng(48, 48, Color.rgb(30 * i, 90, 160))
        }
        val localImages = LocalMarkdownImages(fakeFiles(payloads), hubScope = "hub-grid", machineId = "mac-1", cwd = "/work/repo", cacheDir = tempDir)
        var viewerRequest: ViewerRequest? = null
        val openedFiles = mutableListOf<Pair<String, Int?>>()
        val actions = ChatRowActions(
            session = SessionKey("mac-1", "s-grid"),
            fullText = { "" },
            openPath = { p, l -> openedFiles += p to l },
            paths = null,
            photos = null,
            pictures = { emptyList() },
            openImages = { imgs, idx -> viewerRequest = ViewerRequest(imgs, idx) },
            menu = null,
            retryLineId = null,
            onRetry = {},
            localImages = localImages,
        )
        val lines = (1..7).joinToString("\n") { "`/work/repo/grid/$it.png`" } + "\n\n附带日志 `logs/run.txt:15`。"
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalChatRowActions provides actions) {
                    Column(Modifier.width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                        MessageContent(Item("m-grid", role = "assistant", kind = "text", text = lines), user = false)
                    }
                }
            }
        }
        (1..7).forEach { awaitReadyPicture("$it.png") }

        // All 7 thumbnails are laid out in one 80dp-high horizontal scrollable strip with NO +N badge truncation
        assertEquals(0, rule.onAllNodesWithText("+1").fetchSemanticsNodes().size)
        assertEquals(0, rule.onAllNodesWithContentDescription("6.png +1").fetchSemanticsNodes().size)
        val stripBounds = rule.onNodeWithTag(BACKTICK_IMAGE_STRIP_TAG).getUnclippedBoundsInRoot()
        assertEquals(Tokens.Size.box80.value, stripBounds.height.value, 0.5f)
        val firstTop = rule.onNodeWithContentDescription("1.png").getUnclippedBoundsInRoot().top.value
        val seventhBeforeScroll = rule.onNodeWithContentDescription("7.png").getUnclippedBoundsInRoot()
        assertEquals(firstTop, seventhBeforeScroll.top.value, 0.5f)
        assertEquals(Tokens.Size.box80.value, seventhBeforeScroll.width.value, 0.5f)

        // Swipe strip horizontally and tap the 7th thumbnail -> opens ChatImageViewer with all 7 images at index 6
        rule.onNodeWithTag(BACKTICK_IMAGE_STRIP_TAG).performTouchInput { swipeLeft() }
        rule.waitForIdle()
        val seventhAfterSwipe = rule.onNodeWithContentDescription("7.png").getUnclippedBoundsInRoot()
        assertTrue("Horizontal swipe must scroll 7.png leftward", seventhAfterSwipe.left < seventhBeforeScroll.left)
        rule.onNodeWithContentDescription("7.png").performScrollTo().performClick()
        rule.waitForIdle()
        val stripOpened = checkNotNull(viewerRequest)
        assertEquals((1..7).map { "$it.png" }, stripOpened.images.map(ViewerImage::description))
        assertEquals(6, stripOpened.index)

        // PathLinks.handler routes image paths without line anchors to openImage, while line-anchored code goes to openPath
        val routedImages = mutableListOf<String>()
        val handler = PathLinks.handler(
            outer = object : androidx.compose.ui.platform.UriHandler { override fun openUri(uri: String) = Unit },
            open = { p, l -> openedFiles += p to l },
            openImage = { p -> if (LocalMarkdownPath.isImagePath(p)) { routedImages += p; true } else false },
        )
        handler.openUri(PathLinks.uri("/work/repo/grid/3.png"))
        handler.openUri(PathLinks.uri("logs/run.txt", 15))
        assertEquals(listOf("/work/repo/grid/3.png"), routedImages)
        assertEquals(listOf("logs/run.txt" to 15), openedFiles)
    }

    @Test
    fun rendersThumbnailsPreservesNonImageCapsulesAndSwipesFullGalleryInChatImageViewer() {
        val payloads = mapOf(
            "/work/repo/shots/arch.png" to solidPng(80, 60, Color.rgb(40, 110, 180)),
            "/work/repo/shots/flow.webp" to solidPng(64, 64, Color.rgb(60, 150, 90)),
            "/work/repo/shots/demo.gif" to GIF_2_FRAMES,
            "/work/repo/shots/bare.jpg" to solidPng(64, 64, Color.rgb(190, 90, 60)),
        )
        val statKinds = mapOf(
            "/work/repo/shots/arch.png" to "file",
            "shots/arch.png" to "file",
            "shots/flow.webp" to "file",
            "shots/demo.gif" to "file",
            "/work/repo/shots/bare.jpg" to "file",
            "src/Main.kt" to "file",
            "docs/guide.md" to "file",
        )
        val sessionFiles = fakeFiles(payloads)
        val localImages = LocalMarkdownImages(sessionFiles, hubScope = "hub-1", machineId = "mac-1", cwd = "/work/repo", cacheDir = tempDir)
        val presence = PathPresence(scope, { asked ->
            SessionPathStats(asked.map { p -> SessionPathStat(p, statKinds[p] ?: "missing") })
        })

        val openedPaths = mutableListOf<Pair<String, Int?>>()
        var viewerRequest by mutableStateOf<ViewerRequest?>(null)

        val actions = ChatRowActions(
            session = SessionKey("mac-1", "s-1"),
            fullText = { it.text.orEmpty() },
            openPath = { p, line -> openedPaths += p to line },
            paths = presence,
            photos = null,
            pictures = { emptyList() },
            openImages = { imgs, idx -> viewerRequest = ViewerRequest(imgs, idx) },
            menu = null,
            retryLineId = null,
            onRetry = {},
            localImages = localImages,
        )

        val replyText = """
            ![架构图](/work/repo/shots/arch.png)

            已完成修改，产物如下：
            - 架构原图（去重测试）：`shots/arch.png`
            - 流程图：`shots/flow.webp`
            - 动图演示：`shots/demo.gif`
            - 核心源码：`src/Main.kt`
            - 使用说明：`docs/guide.md`

            另有一张裸路径参考图 /work/repo/shots/bare.jpg。
        """.trimIndent()

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = false) {
                CompositionLocalProvider(LocalChatRowActions provides actions) {
                    Box(Modifier.fillMaxSize()) {
                        Column(Modifier.testTag("chat-row").width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                            MessageContent(Item("m-1", role = "assistant", kind = "text", text = replyText), user = false)
                        }
                        viewerRequest?.let { req ->
                            ChatImageViewer(req.images, req.index, onDismiss = { viewerRequest = null })
                        }
                    }
                }
            }
        }

        // Wait for PathPresence and all 3 inline thumbnails (arch.png once, flow.webp, demo.gif)
        awaitReadyPicture("架构图")
        awaitReadyPicture("flow.webp")
        awaitReadyPicture("demo.gif")

        // Verify arch.png only produced ONE thumbnail node (deduplicated against `shots/arch.png`)
        assertEquals(1, rule.onAllNodesWithContentDescription("架构图").fetchSemanticsNodes().size)

        // Wait for bottom FileChips: Main.kt, guide.md, and bare.jpg appear; inline images do NOT duplicate as bottom capsules
        rule.waitUntil(10_000) {
            rule.onAllNodesWithText("Main.kt").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithText("Main.kt").assertExists()
        rule.onNodeWithText("guide.md").assertExists()
        rule.onNodeWithText("bare.jpg").assertExists()
        assertEquals(0, rule.onAllNodesWithText("flow.webp").fetchSemanticsNodes().size)
        assertEquals(0, rule.onAllNodesWithText("demo.gif").fetchSemanticsNodes().size)

        // Clicking a non-image file capsule opens FilePreview via openPath
        rule.onNodeWithText("Main.kt").performClick()
        rule.waitForIdle()
        assertEquals(listOf("src/Main.kt" to null), openedPaths)
        assertNull(viewerRequest)

        // Clicking `demo.gif` thumbnail opens ChatImageViewer with ALL 4 deduplicated images at index 2 ("3 / 4")
        rule.onNodeWithContentDescription("demo.gif").performClick()
        rule.waitForIdle()
        val opened = checkNotNull(viewerRequest)
        assertEquals(listOf("架构图", "flow.webp", "demo.gif", "bare.jpg"), opened.images.map(ViewerImage::description))
        assertEquals(2, opened.index)
        rule.onNodeWithText("3 / 4").assertExists()

        // Swipe left in ChatImageViewer -> 4 / 4 (bare.jpg), then swipe right twice -> 2 / 4 (flow.webp)
        rule.waitUntil(10_000) {
            rule.onAllNodesWithContentDescription("demo.gif").fetchSemanticsNodes().size >= 2
        }
        rule.onAllNodesWithContentDescription("demo.gif")[1].performTouchInput { swipeLeft() }
        rule.waitForIdle()
        rule.onNodeWithText("4 / 4").assertExists()

        rule.waitUntil(10_000) {
            rule.onAllNodesWithContentDescription("bare.jpg").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithContentDescription("bare.jpg").performTouchInput { swipeRight() }
        rule.waitForIdle()
        rule.onNodeWithText("3 / 4").assertExists()

        // Close ChatImageViewer, then click bare.jpg file capsule -> opens ChatImageViewer at index 3 ("4 / 4")
        rule.onNodeWithContentDescription("关闭").performClick()
        rule.waitForIdle()
        assertNull(viewerRequest)

        rule.onNodeWithText("bare.jpg").performClick()
        rule.waitForIdle()
        val bareOpened = checkNotNull(viewerRequest)
        assertEquals(3, bareOpened.index)
        rule.onNodeWithText("4 / 4").assertExists()
    }

    @Test
    fun degradesGracefullyWhenRemoteFileMissingOrCorruptAndRecoversOnManualRetry() {
        var brokenGifBytes = byteArrayOf(0x00, 0x01, 0x02, 0x03) // invalid image bytes
        val goodPng = solidPng(72, 54, Color.rgb(50, 120, 200))
        val sessionFiles = FakeFiles(
            onDownload = { _, _, resolved, into ->
                when (resolved) {
                    "/work/repo/ok.png" -> {
                        into.writeBytes(goodPng)
                        goodPng.size.toLong()
                    }
                    "/work/repo/corrupt.gif" -> {
                        into.writeBytes(brokenGifBytes)
                        brokenGifBytes.size.toLong()
                    }
                    else -> error("404 not found: $resolved")
                }
            },
        )
        val localImages = LocalMarkdownImages(sessionFiles, hubScope = "hub-err", machineId = "mac-1", cwd = "/work/repo", cacheDir = tempDir)
        var openedViewer: ViewerRequest? = null
        val actions = ChatRowActions(
            session = SessionKey("mac-1", "s-err"),
            fullText = { it.text.orEmpty() },
            openPath = null,
            paths = null,
            photos = null,
            pictures = { emptyList() },
            openImages = { imgs, idx -> openedViewer = ViewerRequest(imgs, idx) },
            menu = null,
            retryLineId = null,
            onRetry = {},
            localImages = localImages,
        )

        val reply = """
            生成结果：

            `/work/repo/ok.png`
            `/work/repo/corrupt.gif`
            `/work/repo/missing.png`
        """.trimIndent()

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalChatRowActions provides actions) {
                    Column(Modifier.width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                        MessageContent(Item("m-err", role = "assistant", kind = "text", text = reply), user = false)
                    }
                }
            }
        }

        awaitReadyPicture("ok.png")
        // Degraded rows keep filename and path info visible instead of leaving unlabeled broken boxes
        rule.waitUntil(10_000) {
            rule.onAllNodesWithText("corrupt.gif").fetchSemanticsNodes().isNotEmpty() &&
                rule.onAllNodesWithText("missing.png").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithText("corrupt.gif").assertExists()
        rule.onNodeWithText("missing.png").assertExists()

        // Clicking ok.png opens viewer with only the healthy image (failed ones excluded from swipe pages)
        rule.onNodeWithContentDescription("ok.png").performClick()
        rule.waitForIdle()
        val healthyOpened = checkNotNull(openedViewer)
        assertEquals(listOf("ok.png"), healthyOpened.images.map(ViewerImage::description))
        assertEquals(0, healthyOpened.index)

        // Fix corrupt.gif and tap its Retry action -> reloads into a ready thumbnail
        brokenGifBytes = GIF_2_FRAMES
        rule.onAllNodesWithText("重试")[0].performClick()
        awaitReadyPicture("corrupt.gif")

        rule.onNodeWithContentDescription("corrupt.gif").performClick()
        rule.waitForIdle()
        val recoveredOpened = checkNotNull(openedViewer)
        assertEquals(listOf("ok.png", "corrupt.gif"), recoveredOpened.images.map(ViewerImage::description))
        assertEquals(1, recoveredOpened.index)
    }

    @Test
    fun rendersAcrossStylesThemesAndFoldableWidths() {
        val payloads = mapOf(
            "/work/repo/a.png" to solidPng(90, 60, Color.rgb(70, 130, 180)),
            "/work/repo/b.gif" to GIF_2_FRAMES,
        )
        val localImages = LocalMarkdownImages(fakeFiles(payloads), hubScope = "hub-style", machineId = "mac-1", cwd = "/work/repo", cacheDir = tempDir)
        val actions = ChatRowActions(
            session = SessionKey("mac-1", "s-style"),
            fullText = { "" },
            openPath = { _, _ -> },
            paths = null,
            photos = null,
            pictures = { emptyList() },
            openImages = { _, _ -> },
            menu = null,
            retryLineId = null,
            onRetry = {},
            localImages = localImages,
        )
        val text = "截图见 `/work/repo/a.png` 与 `/work/repo/b.gif`，文档见 `docs/spec.md`。"
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var widthDp by mutableStateOf(400.dp)

        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalChatRowActions provides actions) {
                    Column(Modifier.width(widthDp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                        MessageContent(Item("m-style", role = "assistant", kind = "text", text = text), user = false)
                    }
                }
            }
        }

        awaitReadyPicture("a.png")
        awaitReadyPicture("b.gif")

        for (s in AppStyle.entries) {
            for (d in listOf(false, true)) {
                for (w in listOf(400.dp, 840.dp)) {
                    style = s
                    dark = d
                    widthDp = w
                    rule.waitForIdle()
                    rule.onNodeWithContentDescription("a.png").assertExists()
                    rule.onNodeWithContentDescription("b.gif").assertExists()
                    rule.onNodeWithText("spec.md").assertExists()
                }
            }
        }
    }

    private fun awaitReadyPicture(label: String) = rule.waitUntil(15_000) {
        rule.onAllNodes(
            SemanticsMatcher("ready picture $label") {
                it.config.getOrNull(SemanticsActions.OnClick)?.label == label
            },
            useUnmergedTree = true,
        ).fetchSemanticsNodes().isNotEmpty()
    }

    private fun fakeFiles(payloads: Map<String, ByteArray>): SessionFiles = FakeFiles(
        onDownload = { _, _, resolved, into ->
            val bytes = payloads[resolved] ?: error("missing $resolved")
            into.writeBytes(bytes)
            bytes.size.toLong()
        },
    )

    private class FakeFiles(
        private val onDownload: suspend (String, String, String, File) -> Long,
    ) : SessionFiles {
        override suspend fun directory(machineId: String, cwd: String, path: String): SessionDirectory = throw UnsupportedOperationException()
        override suspend fun file(machineId: String, cwd: String, path: String): SessionFileContent = throw UnsupportedOperationException()
        override suspend fun download(machineId: String, cwd: String, path: String, into: File): Long = onDownload(machineId, cwd, path, into)
        override suspend fun status(machineId: String, cwd: String): SessionGitStatus = throw UnsupportedOperationException()
        override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean): SessionGitDiff = throw UnsupportedOperationException()
        override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int): SessionGitLog = throw UnsupportedOperationException()
        override suspend fun show(machineId: String, cwd: String, hash: String): SessionGitShow = throw UnsupportedOperationException()
    }

    companion object {
        private val GIF_2_FRAMES: ByteArray = Base64.getDecoder().decode(
            "R0lGODlhAQABAIAAAAAAAP///yH/C05FVFNDQVBFMi4wAwEAAAAh+QQACgAAACwAAAAAAQABAAACAkQBACH5BAAKAAAALAAAAAABAAEAAAICTAEAOw==",
        )

        private fun solidPng(w: Int, h: Int, color: Int): ByteArray {
            val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
            Canvas(bmp).drawColor(color)
            return ByteArrayOutputStream().use { out ->
                bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
                bmp.recycle()
                out.toByteArray()
            }
        }
    }
}
