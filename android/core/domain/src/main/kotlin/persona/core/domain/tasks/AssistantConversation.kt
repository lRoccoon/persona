package persona.core.domain.tasks

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.MessageSource
import persona.core.contracts.ProtocolCompatibility
import persona.core.domain.isOwnMessage
import persona.core.domain.sourceMetadata
import persona.core.domain.sourceOf
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.WorkItem
import persona.core.domain.lines.isTurnInterrupt

/** Display-only partition: the repository and timeline keep every original record and fold range. */
data class AssistantConversation(
    val foreground: List<ChatLine>,
    val background: List<ChatLine>,
    val supervisionActivities: Map<String, SupervisionActivity> = emptyMap(),
) {
    companion object {
        /**
         * [folding]: the main and leader conversations fold their background rounds (#4314, #6595, [BackgroundFolding]); null
         * leaves every round as it was; with any [folding], a routed internal card review ([InternalCardReview]) folds into
         * one line whatever [BackgroundFolding.rounds] says. [inline] (Glass, #4339 C13, iOS `ChatLines.lines`): a quiet round stays in the
         * conversation rather than going to the background record: a supervision round folds into one "Handled in the
         * background" line (with [folding]), and the scheduled and follow-up rounds read as they are unless the background
         * rounds fold. [supervisingConversation]: true for the main and leader conversations; a standalone scheduled or
         * follow-up conversation owns its scheduled/follow-up exchanges and never strips them into the background record.
         */
        fun project(
            lines: List<ChatLine>,
            items: List<Item>,
            folding: BackgroundFolding? = null,
            inline: Boolean = false,
            supervisingConversation: Boolean = true,
            collaborationRoles: Boolean = false,
        ): AssistantConversation {
            val quiet = mutableSetOf<String>()
            val hints = mutableSetOf<String>()
            val quietRoundOf = mutableMapOf<String, String>()
            val quietRounds = mutableMapOf<String, MutableList<Item>>()
            var quietRound: String? = null
            // The folded round each item belongs to (its first input's id), and each such round's source and items.
            val roundOf = mutableMapOf<String, String>()
            val rounds = mutableMapOf<String, Pair<MessageSource, MutableList<Item>>>()
            // A supervision round absorbed into an unanswered owner exchange must not hide that exchange's final reply.
            val answeredAbsorbedRounds = mutableSetOf<String>()
            val absorbedOwnerIdsByRound = mutableMapOf<String, Set<String>>()
            var ownerAwaitingReply = false
            var ownerReplyCandidate = false
            var inOwnerExchange = false
            val ownerInputIds = mutableSetOf<String>()
            var ownerClientMessageId = ""
            var ownerSource: MessageSource? = null
            var ownerRelayMessageId = ""
            var ownerHasNonImage = false
            var previousItem: Item? = null
            var absorbedRound: String? = null
            var round: String? = null
            items.sortedBy { it.seq }.forEach { item ->
                val ownInput = !item.withdrawn && (item.kind == "text" || item.kind == "image") &&
                    item.toolUseId == null && isOwnMessage(item)
                if (ownInput) {
                    // Match the server: record compatibility comes first, then multipart group membership.
                    // An untagged continuation after a tagged send must be a plain image; the reverse requires images only.
                    val clientMessageId = item.clientMsgId.orEmpty()
                    val sameExchange = inOwnerExchange && ownerInputIds.isNotEmpty() &&
                        previousItem?.let { sameTurnInputRecord(it, item) } == true &&
                        sameTurnInputGroupMember(
                            ownerClientMessageId, ownerSource, ownerRelayMessageId, ownerHasNonImage, item,
                        )
                    if (!sameExchange) {
                        ownerInputIds.clear()
                        ownerClientMessageId = ""
                        ownerSource = null
                        ownerRelayMessageId = ""
                        ownerHasNonImage = false
                    }
                    if (ownerClientMessageId.isEmpty()) ownerClientMessageId = clientMessageId
                    if (ownerSource == null) ownerSource = sourceOf(item)
                    if (ownerRelayMessageId.isEmpty()) ownerRelayMessageId = turnInputRelayId(item.text.orEmpty())
                    if (item.kind != "image") ownerHasNonImage = true
                    ownerInputIds += item.id
                    ownerAwaitingReply = true
                    ownerReplyCandidate = false
                    inOwnerExchange = true
                    absorbedRound = null
                }
                if (item.kind == "text" && item.role == "user") {
                    val injected = item.injected
                    val metadata = sourceMetadata(item.text.orEmpty())
                    // Only structured provenance can move a whole exchange out of the conversation.
                    val source = when {
                        item.source != null || injected != null || metadata.found -> sourceOf(item)
                        // Older hubs can persist the canonical supervision frame without provenance fields.
                        collaborationRoles -> sourceOf(item)?.takeIf { it.kind == BackgroundFolding.supervision.kind }
                        else -> null
                    }
                    val systemHint = injected?.kind == "system" && injected.state != "supervise"
                    if (systemHint) hints += item.id
                    else {
                        if (!ownInput) {
                            if (ownerReplyCandidate) ownerAwaitingReply = false
                            ownerReplyCandidate = false
                            inOwnerExchange = false
                            absorbedRound = null
                        }
                        val isSupervision = source?.kind == "supervision" || injected?.kind == "supervision"
                        val isScheduledOrFollowup = injected?.kind != "limit_continue" &&
                            injected?.state !in setOf("limit_continue", "wake") &&
                            (source?.kind in setOf("patrol", "routine", "schedule") ||
                                (source?.kind == "followup" && !source.conversationId.isNullOrBlank()) ||
                                (injected?.kind == "followup" && injected.state in setOf("once", "daily", "interval")) ||
                                injected?.kind in setOf("routine", "patrol", "schedule"))
                        val ownerVisible = source?.ownerVisible == true
                        val roleActivity = collaborationRoles && isSupervision
                        val absorbed = ownerAwaitingReply && (isSupervision || source?.kind == "reaction")
                        if (absorbed) {
                            inOwnerExchange = true
                            absorbedRound = item.id
                            if (ownerInputIds.isNotEmpty()) absorbedOwnerIdsByRound[item.id] = ownerInputIds.toSet()
                        }
                        val quietCandidate = !ownerVisible && !inline && (isSupervision || (supervisingConversation && isScheduledOrFollowup))
                        // A round lasts until the next genuine input, a queued one included; a folded one is drawn, not moved.
                        // A routed internal card review (web #22683) folds whatever the background rounds switch says.
                        round = folding?.takeUnless { ownerVisible && !roleActivity }?.let { f ->
                            source?.takeIf { it.kind == "reaction" }
                                ?: InternalCardReview.of(item)?.messageSource
                                ?: source?.takeIf { roleActivity && it.kind == BackgroundFolding.supervision.kind }
                                ?: BackgroundFolding.supervision.takeIf { (inline || !supervisingConversation) && isSupervision }
                                ?: BackgroundFolding.sourceOf(item)?.takeIf { f.rounds }
                        }?.let { folded ->
                            rounds[item.id] = folded to mutableListOf()
                            item.id
                        }
                        quietRound = if (round == null && quietCandidate) {
                            quietRounds[item.id] = mutableListOf()
                            item.id
                        } else null
                    }
                } else if (item.kind == "image" && item.role == "user" && item.toolUseId == null) {
                    if (!ownInput) {
                        if (ownerReplyCandidate) ownerAwaitingReply = false
                        ownerReplyCandidate = false
                        inOwnerExchange = false
                        absorbedRound = null
                    }
                    quietRound = null
                    round = null
                }
                quietRound?.let { id -> quietRoundOf[item.id] = id; quietRounds.getValue(id) += item }
                round?.let { id -> roundOf[item.id] = id; rounds.getValue(id).second += item }
                // An upstream refusal (#2528) is the user's to see in Persona's chats too, as on the web.
                // A silent model_switch notice (#26575) stays until ModelChanges.markReplyModels folds it onto the next reply.
                if ((item.role == "system" || item.kind == "notice" || item.kind == "recap") &&
                    item.modelRefusal == null &&
                    item.modelSwitch == null
                ) hints += item.id
                // A reply answers the owner only at an exchange boundary: later work makes earlier text an update.
                if (ownerAwaitingReply && inOwnerExchange && item.role == "assistant") {
                    val isReply = when (item.kind) {
                        "text" -> item.narration != true && item.codexHeartbeatQuiet != true && !item.text.isNullOrBlank()
                        "image" -> item.image != null && item.toolUseId == null
                        "visualization" -> item.toolUseId == null
                        else -> false
                    }
                    if (isReply) ownerReplyCandidate = true
                    else if (item.kind in setOf("text", "image", "visualization", "tool_use", "thinking", "fold")) {
                        ownerReplyCandidate = false
                    }
                    absorbedRound?.let { id ->
                        if (ownerReplyCandidate) answeredAbsorbedRounds += id else answeredAbsorbedRounds -= id
                    }
                }
                previousItem = item
            }
            // ChatLines closes a tool-only owner turn at a non-queued supervision input and may emit EmptyResponse.
            // An absorbed final reply resolves that owner's fallback only; unrelated unanswered owners keep theirs.
            val resolvedEmptyResponseOwners = answeredAbsorbedRounds.flatMapTo(mutableSetOf()) {
                absorbedOwnerIdsByRound[it].orEmpty()
            }
            if (quietRounds.isNotEmpty()) {
                val results = items.filter { it.kind == "tool_result" && it.toolUseId != null }.associateBy { it.toolUseId!! }
                for ((id, ordered) in quietRounds) {
                    val live = lines.any { line ->
                        line is ChatLine.Work && line.live && (
                            (line.id == persona.core.domain.lines.LiveWorkId && quietRound == id) ||
                                quietRoundOf[line.id.removePrefix("w-")] == id ||
                                line.steps.any { quietRoundOf[it.originalId()] == id }
                            )
                    }
                    if (id !in answeredAbsorbedRounds && !supervisionVisible(ordered, results, live)) ordered.mapTo(quiet) { it.id }
                }
            }
            val quietGroups = lines.filterIsInstance<ChatLine.Work>().filter { line ->
                line.id.removePrefix("w-") in quiet || line.steps.any { it.originalId() in quiet }
            }.mapTo(mutableSetOf()) { it.id }
            if (quietRound != null && quietRound in quiet) quietGroups += persona.core.domain.lines.LiveWorkId
            val record = mutableListOf<ChatLine>()
            val visible = lines.mapNotNull { line ->
                if (line is ChatLine.EmptyResponse && line.user.id in resolvedEmptyResponseOwners) return@mapNotNull null
                val hidden = when (line) {
                    is ChatLine.Row -> line.id in quiet || line.id in hints
                    is ChatLine.UserImages -> line.images.all { it.id in quiet }
                    is ChatLine.Work -> line.id in quietGroups
                    is ChatLine.Step -> line.groupId in quietGroups || line.step.originalId() in hints
                    is ChatLine.End -> line.groupId in quietGroups
                    // What a quiet run's work looked at goes with its work line.
                    is ChatLine.Viewed -> "w-" + line.id.removePrefix("vi-") in quietGroups
                    is ChatLine.ApiError -> line.id in quiet
                    is ChatLine.EmptyResponse -> line.user.id in quiet
                    is ChatLine.Recaps, is ChatLine.Wakes -> true
                    is ChatLine.Extra -> (line.payload as? AssistantExtra.Feed)?.item?.let(AssistantTaskCards::isBackgroundEvent) == true
                    else -> false
                }
                if (hidden) { record += line; null }
                else if (line is ChatLine.Work) {
                    val clean = line.steps.filterNot { it.originalId() in hints }
                    if (clean != line.steps) record += line
                    if (clean.isEmpty() && !line.live) null else line.copy(steps = clean)
                } else line
            }
            if (folding == null) return AssistantConversation(visible, record)
            // A server scope="background" fold at the tail has no client round of its own; still run the fold pass so
            // it is represented as a lazy unified member instead of a raw work line (#35466).
            val hasUnifiedServerFolds = folding.unified &&
                items.any { it.kind == "fold" && it.fold?.scope == "background" }
            if (rounds.isEmpty() && !hasUnifiedServerFolds) return AssistantConversation(visible, record)
            val activities = mutableMapOf<String, SupervisionActivity>()
            val foreground = fold(visible, items, folding, roundOf, rounds, absorbedOwnerIdsByRound.keys, answeredAbsorbedRounds, liveRound = round,
                activities = activities.takeIf { collaborationRoles })
            return AssistantConversation(foreground, record, activities)
        }

        /**
         * Each folded round's lines, which are consecutive, become one [BackgroundRound] line followed by them while it is
         * open; a round that must stay shown ([supervisionVisible]) keeps its lines as they are. With
         * [BackgroundFolding.unified], consecutive folded rounds coalesce into one [UnifiedBackgroundGroup] summary row.
         */
        private fun fold(
            lines: List<ChatLine>, items: List<Item>, folding: BackgroundFolding, roundOf: Map<String, String>,
            rounds: Map<String, Pair<MessageSource, List<Item>>>, absorbedRounds: Set<String>,
            answeredAbsorbedRounds: Set<String>, liveRound: String?,
            activities: MutableMap<String, SupervisionActivity>?,
        ): List<ChatLine> {
            val workRound = mutableMapOf<String, String>()
            fun of(line: ChatLine): String? = when (line) {
                is ChatLine.Row -> line.row.item?.id?.let(roundOf::get) ?: line.row.steps.firstNotNullOfOrNull { roundOf[it.originalId()] }
                is ChatLine.UserImages -> line.images.firstNotNullOfOrNull { roundOf[it.id] }
                // Working with nothing of this run yet: the run belongs to the round the last input started.
                is ChatLine.Work -> (if (line.id == persona.core.domain.lines.LiveWorkId) liveRound
                    else roundOf[line.id.removePrefix("w-")] ?: line.steps.firstNotNullOfOrNull { roundOf[it.originalId()] })
                    ?.also { workRound[line.id] = it }
                is ChatLine.Collaboration -> roundOf[line.call.use.id]
                is ChatLine.Step -> workRound[line.groupId]
                is ChatLine.End -> workRound[line.groupId]
                is ChatLine.Viewed -> workRound["w-" + line.id.removePrefix("vi-")]
                is ChatLine.ApiError -> roundOf[line.item.id]
                is ChatLine.EmptyResponse -> roundOf[line.user.id]
                else -> null
            }
            val owners = lines.map(::of)
            val results = items.filter { it.kind == "tool_result" && it.toolUseId != null }.associateBy { it.toolUseId!! }
            val ambiguous = if (rounds.values.any { it.first.kind == "reaction" }) {
                items.asSequence().filter { it.kind == "tool_use" || it.kind == "tool_result" }
                    .groupingBy { it.kind to it.toolUseId }.eachCount().filterValues { it > 1 }
                    .keys.mapNotNullTo(mutableSetOf()) { it.second }
            } else emptySet()
            val out = ArrayList<ChatLine>(lines.size)

            /** One foldable run ready to be emitted or coalesced into a unified group. */
            class FoldedBlock(
                val member: UnifiedFoldMember,
                val lineId: String,
                val round: BackgroundRound?,
                val members: List<ChatLine>,
                val open: Boolean,
            )

            fun emitRoundBlock(block: FoldedBlock) {
                val round = block.round ?: return
                out += ChatLine.Extra(block.lineId, round)
                if (block.open) out += block.members
                else out += block.members.filterIsInstance<ChatLine.Collaboration>()
            }

            var groupBuffer = ArrayList<FoldedBlock>()
            fun flushGroup() {
                if (groupBuffer.isEmpty()) return
                val blocks = groupBuffer
                groupBuffer = ArrayList()
                if (!folding.unified) {
                    blocks.forEach { emitRoundBlock(it) }
                    return
                }
                val members = blocks.map { it.member }
                if (members.size == 1) {
                    val only = blocks.single()
                    when (val member = members.single()) {
                        is UnifiedFoldMember.Round -> emitRoundBlock(only)
                        is UnifiedFoldMember.ServerFold -> out += ChatLine.Extra(member.id, member)
                    }
                    return
                }
                val group = coalesceUnifiedGroups(members, folding.open, folding.reveal).single()
                out += ChatLine.Extra(group.id, group)
                if (group.open) {
                    // Timeline expansion: each member keeps its own header and per-round disclosure.
                    blocks.forEach { b ->
                        when (val member = b.member) {
                            is UnifiedFoldMember.Round -> emitRoundBlock(b)
                            is UnifiedFoldMember.ServerFold -> out += ChatLine.Extra(member.id, member)
                        }
                    }
                } else {
                    // Keep the rare role-activity collaboration rows visible under the summary.
                    blocks.forEach { b -> out += b.members.filterIsInstance<ChatLine.Collaboration>() }
                }
            }

            /**
             * A server `scope="background"` placeholder arrives as a `fold` step inside a Work line. Only a line that
             * consists solely of such placeholders is absorbed into the unified run; mixed work lines keep their normal
             * fold rendering so no tool step is lost.
             */
            fun serverBackgroundBlocks(line: ChatLine.Work): List<FoldedBlock>? {
                if (!folding.unified) return null
                val folded = line.steps.mapNotNull { step ->
                    (step as? persona.core.domain.lines.WorkItem.Folded)?.item?.item?.takeIf {
                        it.kind == "fold" && it.fold?.scope == "background"
                    }
                }
                if (folded.isEmpty() || folded.size != line.steps.size) return null
                return folded.map { foldItem ->
                    val fold = foldItem.fold!!
                    val member = UnifiedFoldMember.ServerFold(
                        foldItem = foldItem,
                        category = serverFoldCounts(fold).firstOrNull()?.kind ?: BackgroundFoldCategories.NOTICE,
                        rounds = serverFoldRounds(fold),
                        categories = serverFoldCounts(fold),
                    )
                    FoldedBlock(member = member, lineId = foldItem.id, round = null, members = emptyList(), open = false)
                }
            }

            var i = 0
            while (i < lines.size) {
                val id = owners[i]
                if (id == null) {
                    val serverBlocks = (lines[i] as? ChatLine.Work)?.let(::serverBackgroundBlocks)
                    if (serverBlocks != null) {
                        // Absorb the placeholder(s) into the current unified run; a later real line flushes it.
                        groupBuffer += serverBlocks
                        i++; continue
                    }
                    flushGroup()
                    out += lines[i]; i++; continue
                }
                // Up to the round's last line, so a round is one fold whatever is drawn between its parts.
                val end = owners.lastIndexOf(id)
                val members = lines.subList(i, end + 1)
                i = end + 1
                val live = members.any { (it is ChatLine.Work && it.live) || (it is ChatLine.Collaboration && it.live) }
                val (source, ordered) = rounds.getValue(id)
                val isReview = source.kind == InternalCardReview.KIND
                // Card reviews always fold. Owner-visible replies and requests keep their regular chat rows.
                val legacyPromoted = !isReview && supervisionVisible(ordered, results, live)
                val category = if (folding.unified) {
                    unifiedRoundCategory(ordered, results, source, folding.active, folding.leaderFocused)
                } else null
                val promoted = if (source.kind == "reaction") {
                    id in absorbedRounds || id in answeredAbsorbedRounds || live ||
                        members.any { it is ChatLine.ApiError } || !silentReaction(ordered, results, ambiguous, folding.active)
                } else !isReview && (id in answeredAbsorbedRounds ||
                    if (folding.unified) category == null else legacyPromoted)
                val lineId = BackgroundFolding.lineId(id)
                val disclosureId = if (promoted) id else lineId
                val open = disclosureId in folding.open || ordered.any { it.id == folding.reveal }
                if (activities != null && source.kind == BackgroundFolding.supervision.kind) {
                    val input = ordered.first()
                    val activity = SupervisionActivity(
                        input = input,
                        source = source,
                        promoted = promoted,
                        live = live,
                        open = open,
                        failed = !live && (ordered.any(::isTurnInterrupt) || members.any { it is ChatLine.ApiError }),
                        model = ordered.lastOrNull { it.role == "assistant" && !it.model.isNullOrBlank() }?.model,
                    )
                    activities[id] = activity
                    if (!promoted) activities[lineId] = activity
                }
                if (promoted) {
                    flushGroup()
                    out += members; continue
                }
                val record = members.filterNot { it is ChatLine.Collaboration }
                val summary = if (live || source.kind == "reaction") null else backgroundSummary(ordered, results, source)
                val round = BackgroundRound(lineId, source, live, open, record, summary)
                val resolvedCategory = category ?: BackgroundFoldCategories.NOTICE
                groupBuffer += FoldedBlock(
                    member = UnifiedFoldMember.Round(
                        round = round,
                        category = resolvedCategory,
                        settledApproval = resolvedCategory == BackgroundFoldCategories.SETTLED_APPROVAL,
                    ),
                    lineId = lineId,
                    round = round,
                    members = members,
                    open = open,
                )
            }
            flushGroup()
            return out
        }
    }
}

private fun isTurnInput(item: Item): Boolean = item.role == "user" && item.queued != true &&
    item.toolUseId.isNullOrEmpty() && (item.kind == "text" || item.kind == "image")

private fun turnInputPrefix(id: String): String {
    val separator = id.lastIndexOf('#')
    return if (separator > 0) id.substring(0, separator) else ""
}

/** The server's sameTurnInputRecord: sequence, entry and adjacent-record boundaries all apply before id matching. */
private fun sameTurnInputRecord(previous: Item, candidate: Item): Boolean {
    if (!isTurnInput(previous) || !isTurnInput(candidate)) return false
    val previousPrefix = turnInputPrefix(previous.id)
    val candidatePrefix = turnInputPrefix(candidate.id)
    if (previous.seq > 0 && candidate.seq > 0) {
        if (previous.seq != candidate.seq) return false
        return previousPrefix.isEmpty() || candidatePrefix.isEmpty() || previousPrefix == candidatePrefix
    }
    return previous.seq == 0 && candidate.seq == 0 && previousPrefix.isNotEmpty() &&
        previousPrefix == candidatePrefix && previous.id != candidate.id
}

/** The server's sameTurnInputGroupMember, including its tagged/untagged and provenance boundaries. */
private fun sameTurnInputGroupMember(
    groupClientMessageId: String,
    groupSource: MessageSource?,
    groupRelayMessageId: String,
    groupHasNonImage: Boolean,
    candidate: Item,
): Boolean {
    val candidateClientMessageId = candidate.clientMsgId.orEmpty()
    val candidateSource = sourceOf(candidate)
    val candidateRelayMessageId = turnInputRelayId(candidate.text.orEmpty())
    when {
        groupClientMessageId.isNotEmpty() && candidateClientMessageId.isNotEmpty() -> {
            if (groupClientMessageId != candidateClientMessageId) return false
        }
        groupClientMessageId.isNotEmpty() -> {
            if (candidate.kind != "image" || candidateSource != null || candidateRelayMessageId.isNotEmpty()) return false
        }
        candidateClientMessageId.isNotEmpty() -> {
            if (groupHasNonImage || groupSource != null || groupRelayMessageId.isNotEmpty()) return false
        }
    }
    if (groupRelayMessageId.isNotEmpty() && candidateRelayMessageId.isNotEmpty()) {
        if (groupRelayMessageId != candidateRelayMessageId) return false
    } else if (groupClientMessageId.isEmpty() && candidateClientMessageId.isEmpty()) {
        if (groupRelayMessageId.isNotEmpty() && candidate.kind != "image") return false
        if (candidateRelayMessageId.isNotEmpty() && groupHasNonImage) return false
    }
    if (groupSource != null && candidateSource != null) return groupSource == candidateSource
    if (groupClientMessageId.isNotEmpty() || candidateClientMessageId.isNotEmpty()) return true
    if (groupSource != null) return candidate.kind == "image"
    if (candidateSource != null) return !groupHasNonImage
    return true
}

private val turnInputSourceKind = Regex("\\bkind=\"message-source\"")

/** Read RelayMessageID's metadata without treating malformed or owner-authored blocks as relay provenance. */
private fun turnInputRelayId(raw: String): String {
    val (blocks, _) = ProtocolCompatibility.findLeadingContextBlocks(raw)
    for (block in blocks) {
        if (!turnInputSourceKind.containsMatchIn(block.attributes)) continue
        val metadata = runCatching {
            JsonCodec.parseToJsonElement(block.body.trim()) as? JsonObject
        }.getOrNull() ?: return ""
        if (runCatching { JsonCodec.decodeFromJsonElement(MessageSource.serializer(), metadata) }.isFailure) return ""
        val author = metadata["author"]
        if (author != null && author !is JsonNull && (author as? JsonPrimitive)?.isString != true) return ""
        if (author is JsonPrimitive && author.contentOrNull == "user") return ""
        val relayId = metadata["relay_id"] ?: return ""
        if (relayId is JsonNull) return ""
        return (relayId as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull.orEmpty()
    }
    return ""
}

/** Display state for one supervision turn. Its reply, requests and work remain their own transcript rows. */
data class SupervisionActivity(
    val input: Item,
    val source: MessageSource,
    val promoted: Boolean,
    val live: Boolean,
    val open: Boolean,
    val failed: Boolean,
    val model: String?,
)

private fun WorkItem.originalId(): String = when (this) {
    is WorkItem.Tool -> call.use.id
    is WorkItem.Thought -> item.id
    is WorkItem.Folded -> item.id
    is WorkItem.Narration -> item.id
}
