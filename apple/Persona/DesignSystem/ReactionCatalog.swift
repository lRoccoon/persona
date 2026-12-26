#if os(iOS)
import Foundation

/// Order and original vector artwork follow spec/message-reactions/catalog.json.
enum ReactionCatalog {
    static let quick = ["thumbs_up", "ok", "get", "done", "plus1", "no", "kiss"]
    static let more = ["yes", "minus1", "thumbs_down", "finger_heart", "heart", "joy", "clap", "thanks"]
    static let names: [String: String] = [
        "thumbs_up": String(localized: "Like [Message Reactions]"),
        "ok": String(localized: "OK [Message Reactions]"),
        "get": String(localized: "Got it [Message Reactions]"),
        "done": String(localized: "Done [Message Reactions]"),
        "plus1": String(localized: "Agree [Message Reactions]"),
        "no": String(localized: "No [Message Reactions]"),
        "kiss": String(localized: "Kiss [Message Reactions]"),
        "yes": String(localized: "Yes [Message Reactions]"),
        "minus1": String(localized: "Disagree [Message Reactions]"),
        "thumbs_down": String(localized: "Dislike [Message Reactions]"),
        "finger_heart": String(localized: "Finger heart [Message Reactions]"),
        "heart": String(localized: "Heart [Message Reactions]"),
        "joy": String(localized: "Laugh [Message Reactions]"),
        "clap": String(localized: "Applause [Message Reactions]"),
        "thanks": String(localized: "Thanks [Message Reactions]"),
    ]
    static let owner = String(localized: "You [Message Reactions]")
    static let assistant = String(localized: "Persona [Message Reactions]")
}
#endif
