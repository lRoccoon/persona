import Foundation

extension MigrationBatch.State {
    var label: String {
        switch self {
        case .completed: String(localized: "Move completed")
        case .executing: String(localized: "Moving…")
        case .failed: String(localized: "Move failed")
        case .partial: String(localized: "Move finished with some failures")
        case .undoPartial: String(localized: "Undo finished with some failures")
        case .undoing: String(localized: "Undoing…")
        case .undone: String(localized: "Move undone")
        }
    }
}

extension MigrationItem.Status {
    var label: String {
        switch self {
        case .blocked: String(localized: "Blocked [Assistant Migration]")
        case .busy: String(localized: "In use [Assistant Migration]")
        case .failed: String(localized: "Failed")
        case .inDoubt: String(localized: "Result uncertain")
        case .pending: String(localized: "Waiting")
        case .ready: String(localized: "Ready")
        case .restoreFailed: String(localized: "Restore failed")
        case .running: String(localized: "In progress")
        case .skipped: String(localized: "Skipped [Assistant Migration]")
        case .skippedExists: String(localized: "Already exists; skipped")
        case .succeeded: String(localized: "Moved")
        case .undone: String(localized: "Undone [Assistant Migration]")
        case .unknown: String(localized: "Needs review")
        case .unsupported: String(localized: "Not supported")
        }
    }
}

enum MigrationText {
    static func connection(_ online: Bool) -> String {
        online ? String(localized: "Online") : String(localized: "Offline")
    }

    static func kind(_ code: String) -> String {
        switch code {
        case "conversation": String(localized: "Conversations")
        case "default_machine": String(localized: "Default computer")
        case "file": String(localized: "Files")
        case "inbox_twin": String(localized: "Inbox AI twin")
        case "space": String(localized: "Spaces")
        case "task": String(localized: "Scheduled tasks")
        default: String(localized: "Other items")
        }
    }

    static func compatibility(_ code: String) -> String {
        switch code {
        case "ready", "available", "compatible", "supported", "matched", "exact": String(localized: "Compatible")
        case "mapped", "replaced": String(localized: "Use an alternative")
        case "none", "not_needed", "not_required", "unchanged", "same": String(localized: "No replacement needed")
        case "missing", "unavailable", "unsupported", "blocked": String(localized: "Not supported")
        default: String(localized: "Unknown")
        }
    }

    static func reason(_ code: String) -> String {
        switch code {
        case "already_on_target": String(localized: "The selected computer is already the assistant's default.")
        case "assistant_ports_unavailable": String(localized: "Persona couldn't inspect everything needed for the move. Try again later.")
        case "conversation_status_failed": String(localized: "The conversation's status could not be confirmed.")
        case "conversations_unknown": String(localized: "Persona couldn't inspect the conversations that need to move.")
        case "copied_files_remain_on_undo": String(localized: "Copied personal files remain on the destination computer after undo.")
        case "dependent_conversation_failed": String(localized: "The conversation this step depends on did not move.")
        case "files_depth_limit": String(localized: "The assistant files are nested too deeply to move safely. Review the files before continuing.")
        case "files_directory_limit": String(localized: "There are too many assistant folders to copy safely. Move a smaller set of files manually.")
        case "files_directory_truncated": String(localized: "A file list was too large to inspect completely. Review the assistant files before continuing.")
        case "files_inventory_not_direct_child": String(localized: "The file inventory contains an unexpected nested path. Check again before continuing.")
        case "files_inventory_unknown": String(localized: "Persona couldn't inspect the assistant files.")
        case "files_opt_out": String(localized: "Copied files are off. Assistant files stay on the current computer.")
        case "files_size_limit": String(localized: "An assistant file is too large to copy with this move. Review or move that file separately.")
        case "files_target_unknown": String(localized: "Persona couldn't check whether some files already exist on the destination.")
        case "files_total_limit": String(localized: "The selected assistant files exceed the size limit for this move. Move fewer files or copy them separately.")
        case "files_unsafe_path": String(localized: "A file path isn't safe to copy to another computer. Review the assistant files before continuing.")
        case "inbox_twin_unknown": String(localized: "Persona couldn't inspect the Inbox AI twin.")
        case "independent_spaces_review": String(localized: "Spaces stay independent and are not moved with this batch. Review them separately.")
        case "interrupted": String(localized: "Persona restarted before this step finished. Check its status before retrying.")
        case "opt_out": String(localized: "Turned off for this move.")
        case "own_chat_required": String(localized: "This conversation must stay with its own chat.")
        case "preflight_blocked": String(localized: "Resolve the blockers above before moving.")
        case "reconciled": String(localized: "Persona confirmed the result after reconnecting.")
        case "required_conversation_unavailable": String(localized: "A required conversation is busy or unavailable. Finish or close it, then check again.")
        case "separate_review": String(localized: "This item stays separate and needs review on both computers.")
        case "source_machine_unknown": String(localized: "Choose the computer the assistant currently runs on.")
        case "spaces_unknown": String(localized: "Persona couldn't inspect Spaces. They will stay independent and won't be moved.")
        case "target_exists": String(localized: "A file or folder with this name already exists at the destination, so it will be skipped.")
        case "target_is_directory": String(localized: "A folder with this file's name already exists at the destination, so the file will be skipped.")
        case "target_launcher_mapping_review": String(localized: "The chat launcher will be mapped to the destination computer. Review the result after moving.")
        case "target_launcher_mapping_unknown": String(localized: "Persona couldn't check the chat launcher on the destination computer.")
        case "target_launcher_mapping_unsupported": String(localized: "The destination computer can't use the current chat launcher. Choose another computer.")
        case "target_launcher_unavailable": String(localized: "The destination computer doesn't have a supported way to run Assistant chats.")
        case "target_launcher_unknown": String(localized: "Persona couldn't check how Assistant chats start on the destination computer.")
        case "target_offline": String(localized: "The destination computer is offline. Connect it and try again.")
        case "target_unknown": String(localized: "Persona couldn't inspect the destination computer. Check that it is connected, then check again.")
        case "tasks_unknown": String(localized: "Persona couldn't inspect the scheduled tasks.")
        case "launcher_mapping_review": String(localized: "Check how chats will run on the new computer.")
        case "task_snapshot_unknown": String(localized: "The current task settings couldn’t be saved for undo.")
        case "inbox_twin_snapshot_unknown": String(localized: "The current Inbox AI twin settings couldn’t be saved for undo.")
        case "inbox_twin_unavailable": String(localized: "The Inbox AI twin isn’t available right now.")
        case "switch_preview_missing": String(localized: "Persona couldn’t check whether this conversation can move.")
        case "settlement_pending": String(localized: "Persona is still confirming the result. Check again shortly.")
        case "undo_before_start": String(localized: "The move was undone before this step started.")
        case "restart_recovered": String(localized: "Persona resumed this move after restarting.")
        default: String(localized: "Review this item before continuing.")
        }
    }
}
