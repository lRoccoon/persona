import Foundation
import PersonaWire

// Machine, desktop/screen, launcher, and remote-directory wire models split from Models.swift.

nonisolated struct Machine: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var name: String
    var kind: String
    var icon: String?
    var sshHost: String?
    var online: Bool
    var error: String?
    var hostname: String?
    var os: String?
    var arch: String?
    var home: String?
    var herdrVersion: String?
    var claudeVersion: String?
    var lastSeen: Date?
    /// The machine's personad is not from the hub's build (newer hubs): some answers may be refused until it is deployed.
    var nodeMismatch: Bool?
    /// The machine's personad build.
    var nodeVersion: String?
    /// The hub is installing its own build there (Redeploy); deployError: why the last try did not work.
    var deploying: Bool?
    var deployError: String?
    /// The hub's own answer on updating the node from here (newer hubs): whether it can (`can_deploy`), why not
    /// (`deploy_reason`, in the request's language), and the stage of a deploy that is running (`deploy_phase`:
    /// waiting_idle, transferring, restarting or confirming). nil from older hubs.
    var canDeploy: Bool? = nil
    var deployReason: String? = nil
    var deployPhase: String? = nil
    /// Switching this SSH computer to Persona Link (#10662); nil from older hubs and managers.
    var linkSwitch: MachineLinkSwitch? = nil
    /// OS and hardware (docs/server/machines.md); nil from hubs before machine monitoring, or a machine never connected.
    var system: MachineSystem?
    var engine: MachineEngine = .herdr
    var engines: [DetectedEngine] = []
    /// The set of engine hosts the computer runs (docs/integrations/engines.md "Host sets"); nil from a hub before sets.
    /// `[]` is no terminal engine: `engine` still says herdr then, for older clients.
    var engineHosts: [String]? = nil
    /// The host for a start without an explicit workspace host when the machine has a host set.
    var engineDefault: String? = nil
    /// Its own desktop over VNC (#18142); nil unless it is a Linux computer and the hub's screen-share module is on.
    var desktop: MachineDesktop? = nil
    /// Operating it through Cua Driver; nil while the hub's plugin cua is off or it is not a Mac.
    var computer: MachineComputer? = nil
    /// Its ego lite for the assistant; nil while the hub's plugin ego is off or it is not a Mac.
    var browser: MachineBrowser? = nil
    /// The iPhones paired with it the assistant may operate; nil while the hub's extension iphone is off or it can't reach iPhones.
    var iphone: MachineIPhone? = nil
    /// Sharing its clipboard with the phone (#3064); nil from hubs before it.
    var clipboard: MachineClipboard? = nil
    /// Hub mesh (docs/archive/operations/plan-hub-mesh.md 2.6): the hub that owns the computer in its group, its name, the computer's own
    /// id across hubs, and how the hub reaches it. nil from hubs before the mesh.
    var hubID: String? = nil
    var hubName: String? = nil
    var machineUID: String? = nil
    var route: MachineHubRoute? = nil
    /// The group of paired hubs this machine came from (docs/protocol/multi-hub.md); nil for the default group. The app's own,
    /// never sent by a hub.
    var hubGroup: String? = nil
    /// With several groups, the group's name, for lists to say where a machine is (`title`); nil with one group.
    var groupLabel: String? = nil
    /// `pending` while it waits for the user's It's Mine (feature machine_trust); nil = confirmed. Kept as the hub's
    /// word: another value reads as confirmed.
    var trust: String? = nil
    /// What kind of trouble `error` is (node_service_down, link_offline, never_connected, node_outdated, or a word this
    /// app does not know, which shows `error`); `error` keeps the hub's own words.
    var errorCode: String? = nil
    /// The manager it belongs to (docs/protocol/protocol.md "Per-manager routing"); nil from a hub before managers. While
    /// that manager is offline the computer is too, and only comes back with it (`ManagerRoster.offlineManager`).
    var manager: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, name, kind, icon, online, error, hostname, os, arch, home, system, engine, engines, desktop, computer, browser, iphone, clipboard, route, trust, manager
        case engineHosts = "engine_hosts", engineDefault = "engine_default"
        case errorCode = "error_code"
        case sshHost = "ssh_host", herdrVersion = "herdr_version", claudeVersion = "claude_version", lastSeen = "last_seen"
        case nodeMismatch = "node_mismatch", nodeVersion = "node_version", deploying, deployError = "deploy_error"
        case canDeploy = "can_deploy", deployReason = "deploy_reason", deployPhase = "deploy_phase"
        case linkSwitch = "link_switch"
        case hubID = "hub_id", hubName = "hub_name", machineUID = "machine_uid", hubGroup = "app_hub_group",
             groupLabel = "app_group_label"
    }

    var symbol: String {
        switch icon {
        case "server": Theme.Icon.server
        case "desktop": Theme.Icon.machine
        default: Theme.Icon.laptop
        }
    }
}

/// An SSH computer's eligibility for, or progress through, the hub-owned switch to Persona Link (#10662).
/// `phase` and the reason/error codes stay as wire words so newer hubs remain decodable; clients localize them.
nonisolated struct MachineLinkSwitch: Codable, Hashable, Sendable {
    var available: Bool
    var reason: String?
    var phase: String?
    var error: String?
    var rollbackUnconfirmed: Bool?
    var at: Date?

    init(available: Bool, reason: String? = nil, phase: String? = nil, error: String? = nil,
         rollbackUnconfirmed: Bool? = nil, at: Date? = nil) {
        self.available = available
        self.reason = reason
        self.phase = phase
        self.error = error
        self.rollbackUnconfirmed = rollbackUnconfirmed
        self.at = at
    }

    enum CodingKeys: String, CodingKey {
        case available, reason, phase, error, at
        case rollbackUnconfirmed = "rollback_unconfirmed"
    }
}

// Keep memberwise construction while decoding older hubs and future engines safely.
extension Machine {
    nonisolated init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decode(String.self, forKey: .name)
        kind = try c.decode(String.self, forKey: .kind)
        icon = try c.decodeIfPresent(String.self, forKey: .icon)
        sshHost = try c.decodeIfPresent(String.self, forKey: .sshHost)
        online = try c.decode(Bool.self, forKey: .online)
        error = try c.decodeIfPresent(String.self, forKey: .error)
        hostname = try c.decodeIfPresent(String.self, forKey: .hostname)
        os = try c.decodeIfPresent(String.self, forKey: .os)
        arch = try c.decodeIfPresent(String.self, forKey: .arch)
        home = try c.decodeIfPresent(String.self, forKey: .home)
        herdrVersion = try c.decodeIfPresent(String.self, forKey: .herdrVersion)
        claudeVersion = try c.decodeIfPresent(String.self, forKey: .claudeVersion)
        lastSeen = try c.decodeIfPresent(Date.self, forKey: .lastSeen)
        nodeMismatch = try c.decodeIfPresent(Bool.self, forKey: .nodeMismatch)
        nodeVersion = try c.decodeIfPresent(String.self, forKey: .nodeVersion)
        deploying = try c.decodeIfPresent(Bool.self, forKey: .deploying)
        deployError = try c.decodeIfPresent(String.self, forKey: .deployError)
        canDeploy = try c.decodeIfPresent(Bool.self, forKey: .canDeploy)
        deployReason = try c.decodeIfPresent(String.self, forKey: .deployReason)
        deployPhase = try c.decodeIfPresent(String.self, forKey: .deployPhase)
        linkSwitch = c.decodeLossyIfPresent(MachineLinkSwitch.self, forKey: .linkSwitch)
        system = try c.decodeIfPresent(MachineSystem.self, forKey: .system)
        engine = try c.decodeIfPresent(MachineEngine.self, forKey: .engine) ?? .herdr
        engines = try c.decodeIfPresent([DetectedEngine].self, forKey: .engines) ?? []
        engineHosts = c.decodeLossyIfPresent([String].self, forKey: .engineHosts)
        engineDefault = c.decodeLossyIfPresent(String.self, forKey: .engineDefault)
        desktop = c.decodeLossyIfPresent(MachineDesktop.self, forKey: .desktop)
        computer = c.decodeLossyIfPresent(MachineComputer.self, forKey: .computer)
        browser = c.decodeLossyIfPresent(MachineBrowser.self, forKey: .browser)
        iphone = c.decodeLossyIfPresent(MachineIPhone.self, forKey: .iphone)
        clipboard = c.decodeLossyIfPresent(MachineClipboard.self, forKey: .clipboard)
        hubID = c.decodeLossyIfPresent(String.self, forKey: .hubID)
        hubName = c.decodeLossyIfPresent(String.self, forKey: .hubName)
        machineUID = c.decodeLossyIfPresent(String.self, forKey: .machineUID)
        route = c.decodeLossyIfPresent(MachineHubRoute.self, forKey: .route)
        hubGroup = try c.decodeIfPresent(String.self, forKey: .hubGroup)
        groupLabel = c.decodeLossyIfPresent(String.self, forKey: .groupLabel)
        trust = c.decodeLossyIfPresent(String.self, forKey: .trust)
        errorCode = c.decodeLossyIfPresent(String.self, forKey: .errorCode)
        manager = c.decodeLossyIfPresent(String.self, forKey: .manager)
    }
}

/// How the hub the app is connected to reaches a machine (docs/archive/operations/plan-hub-mesh.md 2.6): directly (`local`, `ssh`,
/// `tailcat`, `link`) or through another hub of its group (`peer`, `hops` links away).
nonisolated struct MachineHubRoute: Codable, Hashable, Sendable {
    var via: String
    var hops: Int = 0
    var rttMS: Int? = nil

    enum CodingKeys: String, CodingKey {
        case via, hops
        case rttMS = "rtt_ms"
    }

    init(via: String, hops: Int = 0, rttMS: Int? = nil) {
        self.via = via
        self.hops = hops
        self.rttMS = rttMS
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        via = c.decodeLossy(String.self, forKey: .via, default: "")
        hops = c.decodeLossy(Int.self, forKey: .hops, default: 0)
        rttMS = c.decodeLossyIfPresent(Int.self, forKey: .rttMS)
    }
}

nonisolated extension Machine {
    /// The group it came from ("" = the default group).
    var group: String {
        get { hubGroup ?? "" }
        set { hubGroup = newValue.isEmpty ? nil : newValue }
    }
    /// Which machine across groups: the same machine id can be in two groups.
    var ref: MachineRef { MachineRef(group: group, id: id) }
    /// What lists call it: its name, and with several groups the group's ("MacBook · Work").
    var title: String { groupLabel.map { "\(name) · \($0)" } ?? name }
    /// Waiting for the user to say it is theirs: no agents, no keys, not offered where a computer is picked.
    var isPending: Bool { trust == "pending" }
    /// Added but never online once (`never_connected`, or waiting with no `last_seen`): not Offline, it was never there.
    var neverConnected: Bool {
        !online && (errorCode == "never_connected" || (isPending && (lastSeen?.timeIntervalSince1970 ?? 0) <= 0))
    }
    /// Its disconnect is expected while the hub moves it from SSH to Persona Link, not a new connection failure.
    var linkSwitchRunning: Bool {
        switch linkSwitch?.phase {
        case "checking", "installing", "connecting", "rolling_back": true
        default: false
        }
    }
}

nonisolated struct MachineEngine: RawRepresentable, Codable, Hashable, CaseIterable, Identifiable, Sendable {
    var rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }
    static let herdr = Self(rawValue: "herdr")
    static let herdrApp = Self(rawValue: "herdr-core")
    static let herdrBoth = Self(rawValue: "herdr-both")
    static let orca = Self(rawValue: "orca")
    /// Tern's terminals (docs/integrations/engines.md): its sessions are spaces, its tabs slots, its blocks panes
    /// (`tern:<block id>`).
    static let tern = Self(rawValue: "tern")
    /// Rex's terminals (docs/integrations/engines.md): its sessions are spaces, its windows slots, its blocks panes
    /// (`rex:<block id>`).
    static let rex = Self(rawValue: "rex")
    /// Paseo's agents (docs/integrations/paseo.md): no terminal; the node runs a bridge to the Paseo daemon.
    static let paseo = Self(rawValue: "paseo")
    /// Cindy's agents (docs/integrations/engines.md): no terminal; the node runs a bridge to Cindy.
    static let cindy = Self(rawValue: "cindy")
    /// T3 Code's threads (docs/integrations/engines.md "T3 Code"): no terminal; the node runs a bridge to T3 Code's server.
    static let t3code = Self(rawValue: "t3code")
    /// No terminal engine: the empty host set (docs/integrations/engines.md "Host sets"), for a computer whose sessions
    /// are only the desktop apps' (#3302). Not a hub engine id: saved as `{"hosts": []}`, and not in `allCases`.
    static let noEngine = Self(rawValue: "none")
    static let allCases: [Self] = [.herdr, .herdrApp, .herdrBoth, .orca, .tern, .rex, .paseo, .cindy, .t3code]
    var id: String { rawValue }
    var name: String {
        switch self {
        case .herdr: "herdr"
        case .herdrApp: "Herdr App"
        case .herdrBoth: "herdr + Herdr App"
        case .orca: "Orca"
        case .tern: "Tern"
        case .rex: "Rex"
        case .paseo: "Paseo"
        case .cindy: "Cindy"
        case .t3code: "T3 Code"
        case .noEngine: String(localized: "No Terminal Engine")
        default: rawValue
        }
    }
    var detail: String? {
        switch self {
        case .herdr: String(localized: "herdr in a terminal")
        case .herdrApp: String(localized: "Terminals in the desktop app")
        case .herdrBoth: String(localized: "Sessions from both the terminal and the desktop app")
        case .orca: String(localized: "Terminals and chats in Orca")
        case .tern: String(localized: "Terminals in Tern")
        case .rex: String(localized: "Terminals in Rex")
        case .paseo: String(localized: "Agents in Paseo")
        case .cindy: String(localized: "Agents in Cindy")
        case .t3code: String(localized: "Agents in T3 Code")
        case .noEngine: String(localized: "Sessions of the desktop apps only")
        default: nil
        }
    }

    /// The hosts a single engine stands for, as the hub's `EngineHostsOf`: herdr and Herdr App for herdr + Herdr App,
    /// else itself.
    static func hosts(of engine: Self) -> [String] {
        engine == .herdrBoth ? [Self.herdr.rawValue, Self.herdrApp.rawValue] : [engine.rawValue]
    }

    /// The default host a single engine stands for: herdr for herdr + Herdr App, else itself.
    static func defaultHost(of engine: Self) -> String { engine == .herdrBoth ? Self.herdr.rawValue : engine.rawValue }

    /// An engine's or a terminal host's name as people see it ("Orca", "Herdr App"), never its raw id: host badges and
    /// the words that name a session's engine (#17056, the web's `engineName`). A host this app does not know keeps its id.
    static func displayName(_ id: String) -> String {
        guard !id.isEmpty, id != Self.noEngine.rawValue else { return id }
        return Self(rawValue: id).name
    }

    init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

nonisolated struct DetectedEngine: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var name: String
    var available: Bool
    var version: String?
    var note: String?
    var state: String? = nil
}

/// What a Mac can do for the live-screen hardware video channel (#3954, docs/extensions/computer-use.md "Live screen
/// video"): the capture-and-encode helper Persona Screen is present (`version` > 0), which codecs it can encode, and
/// whether Screen Recording is granted for it. Absent from a Mac without the helper or from an older node, so the app
/// simply keeps showing RFB. `advertised` is the test the Picture / Quality switcher uses: the node offers the channel
/// at all, so there is a control worth showing.
nonisolated struct MachineScreenVideo: Codable, Hashable, Sendable {
    /// The wire protocol version the helper speaks; 0 or absent means no video.
    var version = 0
    /// The codecs the helper can encode, in preference order ("hevc", "h264").
    var codecs: [String] = []
    /// Screen Recording for Persona Screen: granted | missing | unknown. Missing keeps the phone on RFB.
    var permission: String? = nil
    /// The node has asked macOS for this helper version's grant (once), so Persona Screen is in System Settings' list;
    /// false while macOS's alert is still to come.
    var asked = false
    /// The ffmpeg with libx264 the user installed on the Mac, as its node found and tested it ("ffmpeg 9.0.2", #8859):
    /// x264 can be turned on for the Mac's live screen. Nil: none, or an older node.
    var x264: String? = nil

    enum CodingKeys: String, CodingKey { case version, codecs, permission, asked, x264 }

    init(version: Int = 0, codecs: [String] = [], permission: String? = nil, asked: Bool = false, x264: String? = nil) {
        self.version = version
        self.codecs = codecs
        self.permission = permission
        self.asked = asked
        self.x264 = x264
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decodeIfPresent(Int.self, forKey: .version) ?? 0
        codecs = c.decodeLossy([String].self, forKey: .codecs, default: [])
        permission = try c.decodeIfPresent(String.self, forKey: .permission)
        asked = c.decodeLossy(Bool.self, forKey: .asked, default: false)
        x264 = c.decodeLossyIfPresent(String.self, forKey: .x264)
    }

    /// The node offers the video channel at all: the Picture / Quality switcher appears only then (#3954).
    var advertised: Bool { version > 0 }
}

/// What a Mac can do for pixel scrolling (#7775, docs/extensions/computer-use.md "Pixel scrolling"): its node takes the
/// live screen's scroll records out of the RFB stream for Persona Input (`version`: the record's version it reads), and
/// whether that helper may post events (Accessibility). Absent from a Mac without the helper or from an older node: the
/// phone then scrolls by wheel notches only and never sends a record.
nonisolated struct MachineScreenInput: Codable, Hashable, Sendable {
    /// The record's version the node reads; 0 or absent: none.
    var version = 0
    /// Accessibility (posting events) for Persona Input: granted | missing | unknown.
    var permission: String? = nil
    /// The node has asked macOS for this helper version's permission (once), so Persona Input is in System Settings' list.
    var asked = false

    enum CodingKeys: String, CodingKey { case version, permission, asked }

    init(version: Int = 0, permission: String? = nil, asked: Bool = false) {
        self.version = version
        self.permission = permission
        self.asked = asked
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decodeIfPresent(Int.self, forKey: .version) ?? 0
        permission = try c.decodeIfPresent(String.self, forKey: .permission)
        asked = c.decodeLossy(Bool.self, forKey: .asked, default: false)
    }

    /// The node reads this phone's records (version 1).
    var reads: Bool { version >= 1 }
    /// Scroll records may go: the node reads them and the helper may post them.
    var granted: Bool { reads && permission == "granted" }
}

/// What a Mac can do for the live screen's Phone Screen mode (#9314, docs/extensions/computer-use.md "Phone Screen"): its
/// node's Persona Input can show one window on a portrait virtual display (`version`, the request set it speaks), and
/// whether that helper may move windows (Accessibility). Absent from a Mac without it or an older node: no mode offered.
nonisolated struct MachinePhoneScreen: Codable, Hashable, Sendable {
    var version = 0
    /// Accessibility (moving windows) for Persona Input: granted | missing.
    var permission: String? = nil

    var offered: Bool { version > 0 }
    var granted: Bool { permission == "granted" }
}

/// A request for Phone Screen (#9314): `op` start (`width` × `height`, the picture in points), windows, place (`pid`,
/// `window`) or stop, for the live screen whose RFB stream carries `pair`.
nonisolated struct PhoneScreenRequest: Encodable, Sendable {
    var pair: String
    var op: String
    var width: Double? = nil
    var height: Double? = nil
    var pid: Int32? = nil
    var window: UInt32? = nil
}

/// What the Mac answered: the virtual display and every display (start), the windows, the one placed.
nonisolated struct PhoneScreenReply: Decodable, Sendable {
    var display: MachineDisplay?
    var displays: [MachineDisplay]?
    var windows: [PhoneScreenWindow]?
    var placed: PhoneScreenWindow?
}

/// One of the Mac's windows for Phone Screen: its app, title, and whether it is on the phone's display now.
nonisolated struct PhoneScreenWindow: Decodable, Hashable, Sendable, Identifiable {
    var pid: Int32
    var window: UInt32
    var app: String
    var bundle: String?
    var title: String
    var minimized: Bool?
    var placed: Bool?

    var id: String { "\(pid)/\(window)" }
}

nonisolated extension ModelsWireScope {
    /// A Mac the assistant may operate through Cua Driver (the hub's plugin cua, docs/extensions/computer-use.md). `enabled`: the user
    /// turned it on for this machine; the rest is what its node found when last asked, and only for an enabled one.
    /// A Linux computer's own desktop over VNC (#18142, the hub's proto.Desktop): what its node read of the RFB handshake on
    /// its loopback, before any sign-in. `vnc` says a server greeted; whether a sign-in or the first frame works is only
    /// known once the live screen connects.
    struct MachineDesktop: Codable, Hashable, Sendable {
        @DefaultFalse var vnc: Bool = false
        /// The loopback port it greeted on (configurable on the computer; 5900 by default and from a hub that sends none).
        @LossyOptional var port: Int? = nil
        /// Its greeting ("RFB 003.008").
        @LossyOptional var version: String? = nil
        /// The RFB security types it offered (1 None, 2 VNC Authentication, 19 VeNCrypt, 30 Apple Remote Desktop…).
        @DefaultEmpty var securityTypes: [Int] = []
        /// The live-screen hardware video channel this computer's node advertises (a Windows node with Persona Screen).
        @LossyOptional var screenVideo: MachineScreenVideo? = nil

        enum CodingKeys: String, CodingKey {
            case vnc, port, version
            case securityTypes = "security_types"
            case screenVideo = "screen_video"
        }

        /// The port the live screen's relay opens (…/ports/{port}/connect): the reported one when it is a port, else 5900.
        var vncPort: Int {
            guard let port, (1...65535).contains(port) else { return Self.defaultPort }
            return port
        }

        static let defaultPort = 5900

        /// The RFB security types the live screen's client signs in with (the screen-share module's RFBAuth.preferred;
        /// RFBAuthTests keeps the two the same): None, VNC Authentication, VeNCrypt's Plain, Apple Remote Desktop.
        static let signInTypes: Set<Int> = [1, 2, 19, 30]

        /// The app can sign in to it: it offered one of signInTypes, or offered none the node read (a refusal, or a server
        /// the handshake did not get that far with), which the live screen then explains itself.
        var signsIn: Bool { securityTypes.isEmpty || securityTypes.contains(where: Self.signInTypes.contains) }
    }

    struct MachineComputer: Codable, Hashable, Sendable {
        @DefaultFalse var enabled: Bool = false
        @DefaultFalse var installed: Bool = false
        @LossyOptional var version: String? = nil
        @DefaultFalse var daemon: Bool = false
        /// granted | missing | unknown
        @LossyOptional var accessibility: String? = nil
        @LossyOptional var screenRecording: String? = nil
        /// active | locked | away
        @LossyOptional var desktop: String? = nil
        @DefaultFalse var ready: Bool = false
        /// What is missing and what to do, in Chinese.
        @LossyOptional var note: String? = nil
        /// Installing Cua Driver or asking for its permissions (the page's buttons): the running one, or the last.
        @LossyOptional var job: ComputerJob? = nil
        /// macOS's Screen Sharing answers on the Mac: its live screen can be shown (VNC).
        @DefaultFalse var screenSharing: Bool = false
        /// 「扩展开着时不自动锁屏」 is on for it (#1507 b2).
        @DefaultFalse var noAutoLock: Bool = false
        /// x264 is on for its live screen (#8859; the plugin's screen_x264): its own ffmpeg encodes on a direct LAN route.
        @DefaultFalse var screenX264: Bool = false
        /// cua or lcu. Nil from a hub that only knows Cua Driver.
        @LossyOptional var backend: String? = nil
        /// The official ChatGPT desktop app is installed (LCU's runtime).
        @DefaultFalse var chatgpt: Bool = false
        /// The Mac's displays as arranged in its System Settings, read with `screenSharing` (empty from an older node).
        @DefaultEmpty var displays: [MachineDisplay] = []
        /// The live-screen hardware video channel this Mac can carry (#3954); nil from a Mac without the helper or an older node.
        @LossyOptional var screenVideo: MachineScreenVideo? = nil
        /// Pixel scrolling (#7775); nil from a Mac without Persona Input or an older node.
        @LossyOptional var screenInput: MachineScreenInput? = nil
        /// Phone Screen (#9314); nil from a node or helper without it.
        @LossyOptional var phoneScreen: MachinePhoneScreen? = nil

        enum CodingKeys: String, CodingKey {
            case enabled, installed, version, daemon, accessibility, desktop, ready, note, job, backend, chatgpt, displays
            case screenRecording = "screen_recording", screenSharing = "screen_sharing", noAutoLock = "no_auto_lock", screenVideo = "screen_video"
            case screenInput = "screen_input", screenX264 = "screen_x264", phoneScreen = "phone_screen"
        }

        /// The node has said how it is (a never-asked one has neither a verdict nor a note).
        var checked: Bool { ready || !(note ?? "").isEmpty }

        /// The macOS permissions it still lacks, by their names in System Settings.
        var missingPermissions: [String] {
            [(accessibility, String(localized: "Accessibility", comment: "macOS privacy setting name")), (screenRecording, String(localized: "Screen Recording", comment: "macOS privacy setting name"))].compactMap { $0.0 == "missing" ? $0.1 : nil }
        }
    }

    /// A Mac's ego lite, the browser the assistant drives (the hub's plugin ego, docs/plans/plan-ego-browser.md). `enabled`: the
    /// user turned it on for this machine; the rest is what its node found when last asked.
    struct MachineBrowser: Codable, Hashable, Sendable {
        @DefaultFalse var enabled: Bool = false
        @DefaultFalse var installed: Bool = false
        @LossyOptional var version: String? = nil
        /// Its first-run setup is done; `imported`, that setup took another browser's data.
        @DefaultFalse var setUp: Bool = false
        @DefaultFalse var imported: Bool = false
        /// Chromium's usage statistics: on | off | unknown.
        @LossyOptional var analytics: String? = nil
        @DefaultFalse var ready: Bool = false
        @LossyOptional var note: String? = nil
        @DefaultFalse var screenSharing: Bool = false
        @LossyOptional var job: ComputerJob? = nil
        /// As `MachineComputer.displays`.
        @DefaultEmpty var displays: [MachineDisplay] = []
        /// As `MachineComputer.screenVideo` (#3954): a Mac the plugin ego is on for shares the same live screen and helper.
        @LossyOptional var screenVideo: MachineScreenVideo? = nil
        /// As `MachineComputer.screenInput` (#7775).
        @LossyOptional var screenInput: MachineScreenInput? = nil
        /// Phone Screen (#9314), as for the computer.
        @LossyOptional var phoneScreen: MachinePhoneScreen? = nil

        enum CodingKeys: String, CodingKey {
            case enabled, installed, version, imported, analytics, ready, note, job, displays
            case setUp = "set_up", screenSharing = "screen_sharing", screenVideo = "screen_video", screenInput = "screen_input"
            case phoneScreen = "phone_screen"
        }

        /// The node has said how it is.
        var checked: Bool { ready || installed || !(note ?? "").isEmpty }
    }

    struct Launcher: Codable, Identifiable, Hashable, Sendable {
        var name: String
        /// What people call it where it has a name of its own: a Persona-managed provider's name, or the label a runtime
        /// gives its provider (Paseo's "Grok" for `grok`, #8261); nil for the others, which go by `name` (`title`).
        @LossyOptional var displayName: String? = nil
        var baseURL: String? = nil
        var model: String? = nil
        /// "codex" for plain codex or an alias running it (docs/integrations/codex.md「Starting from the phone」); nil: Claude Code.
        var agent: String? = nil
        /// The configured runtime kind, when the hub supplies one (claude, codex, or another runtime).
        @LossyOptional var agentType: String? = nil
        /// An agent runtime's launcher that can run the Persona assistant (DSH's, docs/integrations/runtimes.md「Assistant」).
        var assistant: Bool? = nil
        /// The runtime accepts manager-owned supervision instructions on a dedicated, per-session policy channel.
        var supervisionPolicy: Bool? = nil
        /// How its last check or start went on the computer the list is for (`GET …/machines/{id}/launchers`,
        /// docs/server/launcher-health.md); nil: never checked, a failure too old to count, or an older hub.
        @LossyOptional var health: LauncherHealth? = nil
        /// A Codex launcher the computer also starts with no first message (docs/integrations/codex.md「Starting without a
        /// first message」); nil from an older computer, whose Codex starts need one.
        var promptOptional: Bool? = nil
        /// Where the computer has it: zshrc, path, persona, a runtime's id, `claude_desktop` (`claudeDesktopSource`) or
        /// `codex_app` (`codexAppSource`).
        var source: String? = nil
        /// A Codex launcher the computer starts in a shell pane the user picked (Run Agent Here) and keeps that pane when the
        /// start fails (#5504); nil from an older computer, where Run Agent Here offers Claude Code only.
        var runHere: Bool? = nil
        /// The permission modes a start on it takes when its agent is not Claude Code (#8261, the node's `permission_modes`:
        /// Paseo's Grok, OpenCode or Codex): `default`, its own approval, sent as no mode, and `bypassPermissions` where it
        /// has an Allow Everything (`StartModes.listed`). Nil for Claude Code's launchers, which take its five, for the
        /// others, which take none, and from an older computer.
        @LossyOptional var permissionModes: [String]? = nil
        /// Agy launchers the node tracks by profile: which Antigravity account/profile this launcher runs under, if any.
        /// Older nodes and non-Agy launchers leave this out; a bare "agy" launcher also has no profile id.
        var profileID: String? = nil
        /// Where this Agy launcher keeps its OAuth credentials ("file" or "keychain"); nil from older nodes.
        var isolationMode: String? = nil
        /// Running Agy sessions this launcher has (quota consumption, health records, cross-account gating); nil from older nodes.
        var activeSessions: Int? = nil
        /// Optional driver capability descriptor for this launcher's family (`proto.Launcher.Driver`).
        /// Nil from older hubs; clients fall back to built-in brand and capability tables.
        @LossyOptional var driver: DriverDescriptorWire? = nil
        var id: String { name }
        /// Resolved driver facts with descriptor priority and built-in/static fallback.
        var resolvedDriver: ResolvedDriver {
            resolveDriver(descriptor: driver, agent: runtimeAgent, defaultToClaudeWhenEmpty: false)
        }
        /// Stack-light family resolution for hot predicates.
        var resolvedFamily: DriverFamily {
            resolveDriverFamily(descriptor: driver, agent: runtimeAgent, defaultToClaudeWhenEmpty: false)
        }
        /// What the pickers show: its display name, the driver descriptor's or built-in CLI's name, or its startup name.
        var title: String {
            let trimmed = displayName?.trimmingCharacters(in: .whitespacesAndNewlines)
            let label = trimmed?.isEmpty == false ? trimmed : nil
            return Self.traeCLITitle(name: name, source: source, agent: runtimeAgent, baseURL: baseURL, displayName: label)
                ?? Self.builtinTitle(name: name, displayName: label, driver: driver)
        }
        /// Canonical product titles shown for built-in launchers when no explicit custom `display_name` is set.
        static let builtinTitles: [String: String] = [
            "claude": DriverDescriptorBuiltins.claude.effectiveDisplayName ?? "Claude Code",
            "codex": DriverDescriptorBuiltins.codex.effectiveDisplayName ?? "Codex",
            "claude-desktop": "Claude Desktop",
            "codex-app": "Codex App",
            "traex": DriverDescriptorBuiltins.traex.effectiveDisplayName ?? Session.traeCLIName,
            "traecli": DriverDescriptorBuiltins.traex.effectiveDisplayName ?? Session.traeCLIName,
            "trae-cli": DriverDescriptorBuiltins.traex.effectiveDisplayName ?? Session.traeCLIName,
            "agy": "Antigravity CLI",
            "omp": "Oh My Pi",
            "cursor": "Cursor",
            "gemini": "Gemini CLI",
        ]
        static func builtinTitle(name: String, displayName: String? = nil, driver: DriverDescriptorWire? = nil) -> String {
            let trimmed = displayName?.trimmingCharacters(in: .whitespacesAndNewlines)
            let label = trimmed?.isEmpty == false ? trimmed : nil
            if let label, label.caseInsensitiveCompare(name) != .orderedSame {
                return label
            }
            if let driver, let driverName = driver.effectiveDisplayName, driver.matchesIdentity(name) {
                return driverName
            }
            return builtinTitles[name.lowercased()] ?? label ?? name
        }
        /// Older hubs and runtime providers can supply a legacy label. Keep other labels chosen by the user.
        static func traeCLITitle(name: String, source: String?, agent: String?, baseURL: String?, displayName: String?) -> String? {
            guard DriverDescriptorBuiltins.traex.matchesIdentity(name),
                  displayName.map(Session.isTraeCLIName) ?? true else { return nil }
            if agent == MachineEngine.paseo.rawValue { return Session.traeCLIName }
            guard isMachineSource(source),
                  DriverDescriptorBuiltins.traex.matchesIdentity(agent) || baseURL == "(traex)"
            else { return nil }
            return Session.traeCLIName
        }
        /// The launcher that starts the session in Claude's desktop app (docs/integrations/claude-integration.md「New sessions
        /// in the desktop app」): with no folder it runs in the app's scratch folder, and a new folder is made for it.
        var startsInDesktopApp: Bool { source == Self.claudeDesktopSource || source == Self.codexAppSource }
        static let claudeDesktopSource = "claude_desktop"
        /// The launcher that starts the chat in the Codex App (#5726, docs/integrations/codex.md):
        /// a Codex launcher (`agent` codex) whose chat with no folder goes among the App's chats in no project.
        static let codexAppSource = "codex_app"
        /// A Codex start sends its first message with it and waits for the thread Codex makes.
        var isCodex: Bool { resolvedFamily == .codex }
        /// A TRAE CLI launcher, resolved via descriptor first and alias-folded fallback.
        var isTraex: Bool { resolvedFamily == .traex }
        /// Claude Code (or an older launcher that does not name an agent).
        var isClaude: Bool {
            if let family = driver?.family, family.isKnown || !family.rawValue.isEmpty {
                return family == .claude
            }
            let kind = runtimeAgent?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            return kind.isEmpty || resolvedFamily == .claude
        }
        /// A CLI launcher discovered on the computer, including the source-less responses of older hubs.
        var isMachineLauncher: Bool { Self.isMachineSource(source) }
        private static func isMachineSource(_ source: String?) -> Bool {
            source == nil || source == "" || source == "zshrc" || source == "path" || source == "builtin"
        }
        /// The node starts Oh My Pi only under its own launcher name.
        var startsOmp: Bool {
            guard name == "omp", isMachineLauncher else { return false }
            guard let kind = runtimeAgent, !kind.isEmpty else { return true }
            return kind == "omp"
        }
        /// The hub's configured kind wins when present; an empty or missing value falls back to the node's agent.
        var runtimeAgent: String? { agentType?.isEmpty == false ? agentType : agent }
        /// Starting it needs a first message: a Codex on a computer that cannot open it without one.
        var needsFirstMessage: Bool {
            if let promptOptional { return isCodex && !promptOptional }
            if driver?.behaviors?.firstMessageDirectStart == true { return false }
            return isCodex
        }

        enum CodingKeys: String, CodingKey {
            case name, model, agent, assistant, health, source, driver
            case displayName = "display_name", agentType = "agent_type", supervisionPolicy = "supervision_policy"
            case baseURL = "base_url"
            case promptOptional = "prompt_optional"
            case runHere = "run_here"
            case permissionModes = "permission_modes"
            case profileID = "profile_id"
            case isolationMode = "isolation_mode"
            case activeSessions = "active_sessions"
        }
    }
}

typealias MachineDesktop = ModelsWireScope.MachineDesktop
typealias MachineComputer = ModelsWireScope.MachineComputer
typealias MachineBrowser = ModelsWireScope.MachineBrowser
typealias Launcher = ModelsWireScope.Launcher

/// One of a Mac's displays, as its node read it (docs/extensions/computer-use.md "Displays"): the frame in points in the
/// global display space (origin at the top-left corner of the main display, y down); `id` is macOS's display number.
nonisolated struct MachineDisplay: Codable, Hashable, Sendable {
    var id: Int
    var x: Double
    var y: Double
    var width: Double
    var height: Double
    var main: Bool = false
    /// Pixels per point (2 for Retina, #9314): Screen Sharing draws each display at its own pixels. 0 from an older node.
    var scale: Double = 0

    init(id: Int, x: Double, y: Double, width: Double, height: Double, main: Bool = false, scale: Double = 0) {
        self.id = id
        self.x = x
        self.y = y
        self.width = width
        self.height = height
        self.main = main
        self.scale = scale
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int.self, forKey: .id)
        x = try c.decode(Double.self, forKey: .x)
        y = try c.decode(Double.self, forKey: .y)
        width = try c.decode(Double.self, forKey: .width)
        height = try c.decode(Double.self, forKey: .height)
        main = try c.decodeIfPresent(Bool.self, forKey: .main) ?? false
        scale = c.decodeLossy(Double.self, forKey: .scale, default: 0)
    }

    var frame: CGRect { CGRect(x: x, y: y, width: width, height: height) }
}

/// One install or grant the node runs for the machine page (docs/extensions/computer-use.md「One-tap installation」).
/// An app the user always allowed the assistant to operate on a Mac (docs/extensions/computer-use.md「Locking, preventing sleep and per-App approval」c).
nonisolated struct ComputerApp: Codable, Hashable, Sendable, Identifiable {
    var bundleID: String
    var name: String
    var id: String { bundleID }

    enum CodingKeys: String, CodingKey {
        case bundleID = "bundle_id", name
    }
}

nonisolated struct ComputerJob: Codable, Hashable, Sendable {
    /// install | grant (Cua, ego); pair | forget | install | prepare (an iPhone's, #8199)
    var kind: String
    /// running | done | failed | cancelled
    var state: String
    var step: String? = nil
    var error: String? = nil
    /// An iPhone job's code: while it runs, what it waits for at the phone (trust_pending, locked); once failed, why.
    var code: String? = nil
    /// An iPhone job's iPhone.
    var device: String? = nil
    /// The computer's start time, shared by every status for this job.
    var started: Date? = nil

    var running: Bool { state == "running" }
}

extension Machine {
    nonisolated var engineName: String {
        engineHosts?.isEmpty == true ? MachineEngine.noEngine.name : engines.first { $0.id == engine.rawValue }?.name ?? engine.name
    }

    /// An engine's name on this computer: the node's own words, else this app's (`MachineEngine.displayName`).
    nonisolated func engineName(_ id: String) -> String {
        if let named = engines.first(where: { $0.id == id })?.name, !named.isEmpty { return named }
        return MachineEngine.displayName(id)
    }

    /// The computer enables several engines that no single choice stands for (herdr, Orca and Paseo checked on the web,
    /// #17052): Choose Engine can show only one, so it names the set, points to the web to edit it, and a pick inside it
    /// only moves the default (`EngineSelectionModel.saveOf`). herdr with Herdr App and herdr the default is the
    /// herdr + Herdr App choice, not a set. The same rule as Android's `Engines.isSet`.
    nonisolated var isEngineSet: Bool {
        guard let hosts = engineHosts, hosts.count >= 2 else { return false }
        let fallback = engine.rawValue
        let chosen = engineDefault.flatMap { $0.isEmpty ? nil : $0 } ?? fallback
        return Set(hosts) != Set(MachineEngine.hosts(of: engine)) || chosen != MachineEngine.defaultHost(of: engine)
    }

    /// A set's default engine, where new sessions from the phone start; the computer's engine from a hub that sent none.
    nonisolated var engineSetDefault: String {
        if let engineDefault, !engineDefault.isEmpty, engineHosts?.contains(engineDefault) == true { return engineDefault }
        return engine.rawValue.isEmpty ? MachineEngine.herdr.rawValue : engine.rawValue
    }

    /// A set's engines by name, in the hub's order: "herdr + Orca + Paseo".
    nonisolated var engineSetNames: String { (engineHosts ?? []).map { engineName($0) }.joined(separator: " + ") }

    /// What the machine page says the computer runs: the whole set when no single choice stands for it, else its engine.
    nonisolated var engineSummary: String { isEngineSet ? engineSetNames : engineName }

    /// The engines the computer enables: its host set, else the set its single engine stands for (an older hub).
    nonisolated var enabledHosts: [String] { engineHosts ?? MachineEngine.hosts(of: engine) }

    /// The engine its new sessions start in, by name, for words that say where to start one ("in Orca on this machine");
    /// herdr for a computer with no terminal engine, as Android says it.
    nonisolated var startEngineName: String {
        guard engineHosts?.isEmpty != true else { return MachineEngine.herdr.name }
        return engineName(isEngineSet ? engineSetDefault : (defaultStartHost ?? engine.rawValue))
    }

    /// The host a new session uses without a workspace. Older hubs report only the legacy engine.
    nonisolated var defaultStartHost: String? {
        guard engineHosts?.isEmpty != true else { return nil }
        if let engineDefault, !engineDefault.isEmpty { return engineDefault }
        return engine == .herdrBoth ? MachineEngine.herdr.rawValue : engine.rawValue
    }

    /// An explicit workspace host wins over the machine default, provided the machine enables it.
    nonisolated func supportsOmpStartModel(host: String?) -> Bool {
        let herdr = MachineEngine.herdr.rawValue
        let orca = MachineEngine.orca.rawValue
        let target: String? = if let host, !host.isEmpty { host } else { defaultStartHost }
        guard let target, target == herdr || target == orca else { return false }
        if let engineHosts { return engineHosts.contains(target) }
        if target == herdr { return engine == .herdr || engine == .herdrBoth }
        return engine == .orca
    }
}

/// A launcher's health on one computer (#1643): the hub's record of its latest check or Agent start there, within the
/// hours a failure counts. `state` ok / failing / repairing / blocked; `kind` the failure's class (not_in_terminal,
/// auth, model_route, cli_outdated, timeout, other); `error` the redacted raw text.
nonisolated struct LauncherHealth: Codable, Hashable, Sendable {
    var state: String
    var kind: String? = nil
    var error: String? = nil
    var checkedAt: Date? = nil

    enum CodingKeys: String, CodingKey {
        case state, kind, error
        case checkedAt = "checked_at"
    }

    static let blockedState = "blocked"
    /// A start's new terminal tab could not run the launcher or its claude, though the login shell can (#1642).
    static let notInTerminalKind = "not_in_terminal"
}

extension Launcher {
    /// Runs Claude Code or Codex, or is an agent runtime's launcher that says it can: what the Persona assistant can
    /// use (headless `claude -p`, `codex app-server`, the runtime). Mirrors the hub's assistant catalog and the web's
    /// `runsAssistant` (#12569): native Claude Code/Codex launchers, Persona-managed providers of those engines,
    /// managed Codex included, and runtimes that advertise the assistant. Other agents (TRAE CLI…) are left out; the
    /// node refuses them with a reason too.
    var runsAssistant: Bool {
        if let assistant { return assistant }
        if let uses = driver?.uses { return uses.hostedAssistant }
        guard baseURL != "(traex)" else { return false }
        // Older hubs can ignore purpose=assistant. A runtime's provider is not a shell command; keep the shell fallback
        // for hubs without capabilities. The hub's configured kind wins over the node's agent (`runtimeAgent`).
        let managed = source == "persona" || source == LegacyNames.product
        guard isMachineLauncher || managed else { return false }
        return isClaude || isCodex
    }
}

/// A launcher or provider the main chat can't run on a machine, and why in the hub's words
/// (`unavailable` of `GET …/machines/{id}/launchers?purpose=assistant`, #5033). New Agent's list (`agent.new`) has
/// the same shape for the Persona-managed providers whose own-service rule leaves them out there (#8109).
nonisolated struct UnavailableLauncher: Codable, Identifiable, Hashable, Sendable {
    var name: String
    var displayName: String?
    /// launcher | api
    var kind: String?
    var agent: String?
    /// A direct API provider's protocol: messages | responses | chat.
    var api: String?
    /// The hub's machine-readable refusal code (`launcher_out_of_scope`, `api_protocol`…).
    var code: String?
    /// The refusal, in the request's language.
    var reason: String
    var id: String { name }

    enum CodingKeys: String, CodingKey {
        case name, kind, agent, code, reason
        case displayName = "display_name", api
    }
}

nonisolated struct DirEntry: Codable, Hashable, Sendable, Identifiable {
    var name: String
    var path: String
    var isGit: Bool
    var id: String { path }
    enum CodingKeys: String, CodingKey { case name, path; case isGit = "is_git" }
}

nonisolated struct RecentDir: Codable, Hashable, Sendable, Identifiable {
    var path: String
    var name: String
    var lastUsed: Date?
    var id: String { path }
    enum CodingKeys: String, CodingKey { case path, name; case lastUsed = "last_used" }
}

nonisolated struct DirList: Codable, Sendable {
    var path: String
    var parent: String?
    var entries: [DirEntry]
    var recent: [RecentDir]?
}
