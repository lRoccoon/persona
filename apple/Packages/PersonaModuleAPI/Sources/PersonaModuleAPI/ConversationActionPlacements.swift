import PersonaWire

/// Message actions registered by the iOS transcript host.
public enum MessageFooterPlacement: String, CaseIterable, Sendable {
    case copy = "core/message.copy"
    case fork = "core/message.fork"
    case quote = "core/message.quote"
    case translate = "core/message.translate"
    case turnUsage = "core/message.turn-usage"
    case forward = "core/message.forward"
    case shareImage = "core/message.share-image"
    case star = "core/message.star"
    case react = "core/message.react"
    case edit = "core/message.edit"
    case selectText = "core/message.select-text"
    case rewindConversation = "core/message.rewind-conversation"
    case rewindCode = "core/message.rewind-code"
    case delete = "core/message.delete"
    case selectMessages = "core/message.select-messages"

    /// Only actions already offered by the native long press have a fallback on older hubs.
    private static let nativeMenu: Set<Self> = [
        .copy, .fork, .quote, .translate, .turnUsage, .forward, .shareImage, .star, .edit,
        .selectText, .rewindConversation, .rewindCode, .delete, .selectMessages,
    ]

    public var nativeVisibility: UIPlacementVisibility { Self.nativeMenu.contains(self) ? .more : .hidden }

    public func visibility(in projection: UIPlacementProjection?) -> UIPlacementVisibility {
        projection?.deviceVisibility(of: id) ?? nativeVisibility
    }

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/message.footer"), entries: Set(allCases.map(\.id))
    )
}

/// Optional controls registered by the iOS composer. Input, Send and Stop belong to the host.
public enum ComposerActionPlacement: String, CaseIterable, Sendable {
    case openAttachments = "core/composer.open-attachments"
    case model = "core/composer.model"
    case dictation = "module/voice/dictation"
    case expand = "core/composer.expand"
    case attachLocal = "core/composer.attach-local"
    case referenceFile = "core/composer.reference-file"
    case referenceSession = "core/composer.reference-session"
    case referenceKnowledge = "core/composer.reference-knowledge"
    case referenceTodo = "core/composer.reference-todo"
    case referenceInbox = "core/composer.reference-inbox"
    case camera = "core/composer.camera"
    case scanDocument = "core/composer.scan-document"
    case glassesPhoto = "module/glasses/photo"
    case extensionPrompts = "core/composer.extension-prompts"
    case voiceCall = "module/voice/call"
    case pinConversationModel = "core/composer.pin-conversation-model"

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .openAttachments, .model, .dictation, .expand: .pinned
        case .attachLocal, .referenceFile, .referenceSession: .more
        case .referenceKnowledge, .referenceTodo, .referenceInbox, .camera, .scanDocument,
             .glassesPhoto, .extensionPrompts, .voiceCall, .pinConversationModel: .hidden
        }
    }

    /// The catalog starts new bindings hidden. Registering a control that already shipped must
    /// preserve its native position until the owner makes a choice for this device.
    public var fixedPosition: UIPlacementVisibility? {
        switch self {
        case .referenceKnowledge, .referenceTodo, .referenceInbox, .camera, .scanDocument,
             .glassesPhoto, .extensionPrompts: .more
        case .voiceCall, .pinConversationModel: .pinned
        default: nil
        }
    }

    public var nativeVisibility: UIPlacementVisibility { fixedPosition ?? defaultVisibility }

    public func shows(in projection: UIPlacementProjection?) -> Bool {
        (projection?.deviceVisibility(of: id) ?? nativeVisibility) != .hidden
    }

    public static func attachment(module: ModuleID, action: String) -> Self? {
        guard module == "glasses", action == "glasses" else { return nil }
        return .glassesPhoto
    }

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/composer.actions"), entries: Set(allCases.map(\.id)),
        entryVariants: [model.id: Set(ComposerModelVariant.allCases.map(\.id))]
    )
}

/// The native model menu stays in the composer. An unfamiliar slot or face uses the original button.
public enum ComposerModelVariant: String, CaseIterable, Sendable {
    case full, compact

    public var id: UIPlacementEntryVariantID { UIPlacementEntryVariantID(rawValue) }

    public init(in placement: UIPlacementProjection?) {
        guard let entry = placement?.entries.first(where: { $0.id == ComposerActionPlacement.model.id }),
              entry.slot == nil || entry.slot == UIPlacementSlotID("in-composer"),
              let variant = entry.variant.flatMap({ Self(rawValue: $0.rawValue) }) else {
            self = .full
            return
        }
        self = variant
    }
}

/// The iPhone's optional bottom bar destination. The host always supplies the primary tabs.
public enum PhoneTabPlacement {
    public static let messages = UIPlacementID("core/navigation.phone-messages")
    public static let region = UIPlacementRegion(id: UIPlacementRegionID("core/navigation.mobile-tab-bar"), entries: [messages])
}

/// The optional Antigravity account-management shortcut in the iOS account picker. Selecting an
/// account is the essential model path; opening the management sheet is optional and starts hidden.
public enum AgyAccountsPlacement: String, CaseIterable, Sendable {
    case manageAccounts = "core/model.agy-manage-accounts"

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/model.agy-accounts"), entries: Set(allCases.map(\.id))
    )

    /// Whether the shortcut is shown. A projection without the entry predates the region and keeps
    /// the shipped shortcut, matching the Web projection's legacy exposure.
    public func shows(in projection: UIPlacementProjection?) -> Bool {
        projection?.visibility(of: id) != .hidden
    }
}
