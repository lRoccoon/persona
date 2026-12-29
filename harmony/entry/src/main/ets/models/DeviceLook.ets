import { common } from '@kit.AbilityKit';
import { BusinessError } from '@kit.BasicServicesKit';
import { fileIo, fileUri } from '@kit.CoreFileKit';
import { image } from '@kit.ImageKit';
import { HttpFailure } from '../platform/HubTransport';
import { LocalStore } from '../platform/LocalStore';
import { Haptics } from '../platform/Haptics';
import type { HubRepository } from './HubRepository';
import { Wire } from './Wire';
import type { ClientModel } from './ClientModel';
import { chooseDeviceLookAvatarFile, deviceLookPackageJSON, deviceLookPalette, parseDeviceLookPackage, validAccentId,
  validDeviceLookFile, validDeviceLookOwner, validDeviceLookPackageId, validDeviceLookRev,
  DEVICE_LOOK_MAX_AVATAR_BYTES, DEVICE_LOOK_MAX_PACKAGE_BYTES,
  type DeviceLookPackage, type DeviceLookPackageColors, type DeviceLookPalette } from '../core/DeviceLook';

const HIDDEN_CHAT_TOOLS_KEY: string = 'ui.hiddenChatTools';
const STORAGE_KEY: string = 'device-look';
const SIDEBAR_CONVERSATION_TREE_KEY: string = 'ui.sidebarConversationTree';
const PHONE_CHATS_ENABLED_KEY: string = 'labs.phoneChats';
const BUILTIN_ID: string = 'persona';
const BUILTIN_KEY: string = 'builtin:persona';
const MAX_AVATAR_BYTES: number = DEVICE_LOOK_MAX_AVATAR_BYTES;
const MAX_THUMBNAIL_BYTES: number = 8 * 1024 * 1024;
const MAX_REMOTE_PACKAGES: number = 32;
const AVATAR_PIXELS: number = 128;

/** A selectable real avatar: the bundled Mochi or a validated Hub package image. */
@ObservedV2
export class DeviceLookAvatar {
  id: string = '';
  @Trace name: string = '';
  @Trace subtitle: string = '';
  @Trace imagePath: string = '';
  rev: string = '';
  profileId: string = '';
  hubId: string = '';
  file: string = '';
  ownerName: string = '';
  infoJSON: string = '';
  packageInfo: DeviceLookPackage | undefined = undefined;
  constructor(id: string, name: string, subtitle: string = '', imagePath: string = '', rev: string = '',
    profileId: string = '', hubId: string = '', file: string = '', infoJSON: string = '', packageInfo?: DeviceLookPackage,
    ownerName: string = '') {
    this.id = id; this.name = name; this.subtitle = subtitle; this.imagePath = imagePath;
    this.rev = rev; this.profileId = profileId; this.hubId = hubId; this.file = file;
    this.infoJSON = infoJSON; this.packageInfo = packageInfo; this.ownerName = ownerName;
  }
  isBuiltin(): boolean { return this.id === BUILTIN_ID; }
  imageUri(): string { return this.imagePath ? fileUri.getUriFromPath(this.imagePath) : ''; }
  optionKey(): string { return this.isBuiltin() ? BUILTIN_KEY : JSON.stringify([this.profileId, this.hubId, this.id, this.rev]); }
}

/** Device-wide Avatar, Accent, and row density preferences with private Hub avatar thumbnails. */
@ObservedV2
export class DeviceLook {
  @Trace selectedAvatar: DeviceLookAvatar = new DeviceLookAvatar(BUILTIN_ID, 'Mochi');
  @Trace accentId: string = 'style';
  @Trace density: string = 'standard';
  @Trace private agentRowStyle:string='avatar';
  @Trace private agentCompactList:boolean=false;
  @Trace phoneNavigation: string = 'separate';
  @Trace hiddenChatTools: string[] = [];
  @Trace composerGlow: boolean = false;
  @Trace returnSends: boolean = false;
  @Trace hapticsEnabled: boolean = true;
  @Trace sidebarConversationTreeEnabled: boolean = true;
  @Trace phoneChatsEnabled: boolean = false;
  @Trace avatars: DeviceLookAvatar[] = [new DeviceLookAvatar(BUILTIN_ID, 'Mochi')];
  @Trace busy: boolean = false;
  @Trace error: string = '';
  @Trace pictures: number = 0;
  @Trace ready: boolean = false;

  private storage: LocalStore | undefined = undefined;
  private cacheRoot: string = '';
  private boundClient: ClientModel | undefined = undefined;
  private bindRevision: number = 0;
  private boundPairing: number = 0;
  private busySeq: number = 0;
  private activeBusyToken: number = 0;
  private commitTail: Promise<void> = Promise.resolve();
  private forgetEpochs: Map<string, number> = new Map<string, number>();
  private fileSequence: number = 0;
  private changeHandler: (() => void) | undefined = undefined;
  private initializing: Promise<void> | undefined;
  private savedSidebarConversationTree: boolean = true;
  private sidebarConversationTreeRevision: number = 0;
  private sidebarConversationTreeListeners: Set<(enabled: boolean) => void> = new Set();
  private savedPhoneChatsEnabled: boolean = false;
  private phoneChatsRevision: number = 0;
  private phoneChatsListeners: Set<(enabled: boolean) => void> = new Set();

  get avatarId(): string { return this.selectedAvatar.id; }
  get avatarKey(): string { return this.selectedAvatar.optionKey(); }
  get avatarName(): string { return this.selectedAvatar.name; }
  get avatarPath(): string { return this.selectedAvatar.imagePath; }
  get avatarUri(): string { return this.selectedAvatar.imageUri(); }
  get avatarColors(): DeviceLookPackageColors | undefined { return this.selectedAvatar.packageInfo?.colors; }

  /** Root calls this once with the Ability context; settings live in a non-Hub-owned LocalStore key. */
  async initialize(context: common.UIAbilityContext): Promise<void> {
    if (this.initializing) return this.initializing;
    this.ready = false;
    const task = this.initializeStore(context); this.initializing = task;
    try { await task; this.ready = true; }
    catch (error) { await this.storage?.close().catch(() => {}); this.storage = undefined; this.initializing = undefined; throw error as Error; }
  }

  private async initializeStore(context: common.UIAbilityContext): Promise<void> {
    if (!context.filesDir) throw new Error('storage_unavailable');
    this.cacheRoot = context.filesDir + '/device-look/avatars';
    const store = new LocalStore();
    await store.open(context);
    this.storage = store;
    try { await fileIo.stat(this.cacheRoot); } catch (_) { await fileIo.mkdir(this.cacheRoot, true); }
    await this.restore();
    this.hiddenChatTools = await store.get(HIDDEN_CHAT_TOOLS_KEY)
      .then((raw: string) => Wire.strings(Wire.parse(raw), 'hidden')).catch((): string[] => []);
    this.composerGlow = await store.get('ui.composerGlow').catch(() => '') === 'true';
    this.returnSends = await store.get('ui.returnSends').catch(() => '') === 'true';
    this.hapticsEnabled = (await store.get('ui.hapticsEnabled').catch(() => '')) !== 'false';
    Haptics.setEnabled(this.hapticsEnabled);
    this.savedSidebarConversationTree = (await store.get(SIDEBAR_CONVERSATION_TREE_KEY).catch(() => '')) !== 'false';
    this.publishSidebarConversationTree(this.savedSidebarConversationTree);
    const savedPhoneChatsRaw = (await store.get(PHONE_CHATS_ENABLED_KEY).catch(() => '')).trim().toLowerCase();
    this.savedPhoneChatsEnabled = savedPhoneChatsRaw === '1' || savedPhoneChatsRaw === 'true';
    this.publishPhoneChatsEnabled(this.savedPhoneChatsEnabled);
  }

  private beginBusy(): number {
    const token = ++this.busySeq;
    this.activeBusyToken = token;
    this.busy = true;
    return token;
  }

  private endBusy(token: number): void {
    if (this.activeBusyToken === token) {
      this.activeBusyToken = 0;
      this.busy = false;
    }
  }

  private clearBusy(): void {
    this.activeBusyToken = 0;
    this.busy = false;
  }

  /** Binds to the current Hub. An older Hub uses its documented `/personas` list after `/looks` returns 404. */
  async bind(client: ClientModel | undefined): Promise<void> {
    const revision = ++this.bindRevision;
    this.boundClient = client;
    this.boundPairing = client?.pairingRevision() || 0;
    this.error = ''; this.clearBusy();
    if (!client || !client.connected || client.demo) {
      const options = await this.offlineOptions();
      if (revision !== this.bindRevision) return;
      this.avatars = options;
      this.changed();
      return;
    }
    let repository: HubRepository;
    try { repository = client.repo(); }
    catch (_) {
      const options = await this.offlineOptions();
      if (revision !== this.bindRevision) return;
      this.avatars = options;
      this.changed();
      return;
    }
    const generation = client.connectionGeneration(), scope = client.scope();
    const admitted = (): boolean => this.admits(client, repository, generation, scope, revision);
    const busyToken = this.beginBusy();
    try {
      await this.commitTail;
      if (!admitted()) return;
      await this.pruneCache(this.cacheRoot, this.selectedAvatar.imagePath);
      if (!admitted()) return;
      let response: Record<string, Object>;
      try {
        response = Wire.parse(await repository.transport.request('/api/v1/looks'));
      } catch (error) {
        if (!(error instanceof HttpFailure && error.status === 404)) throw error as Error;
        if (!admitted()) return;
        response = Wire.parse(await repository.transport.request('/api/v1/personas'));
      }
      if (!admitted()) return;
      let rows = Wire.rows(response, 'looks');
      if (!rows.length) rows = Wire.rows(response, 'personas');
      const profileId = client.profile.id, hubId = client.profile.hubId;
      if (!validDeviceLookOwner(profileId) || !validDeviceLookOwner(hubId)) {
        const offline = await this.offlineOptions();
        if (!admitted()) return;
        this.error = 'device_look_owner_unavailable';
        this.avatars = offline;
        this.changed();
        return;
      }
      const packages: DeviceLookPackage[] = [];
      const seen: Set<string> = new Set<string>();
      const infoJSONs: Map<string, string> = new Map<string, string>();
      for (const item of rows.slice(0, MAX_REMOTE_PACKAGES)) {
        const nested = Wire.object(item, 'pack');
        const raw = Object.keys(nested).length ? nested : item;
        const parsed = parseDeviceLookPackage(raw);
        if (!parsed) continue;
        const key = JSON.stringify([profileId, hubId, parsed.id, parsed.rev]);
        if (seen.has(key)) continue;
        seen.add(key); packages.push(parsed); infoJSONs.set(key, deviceLookPackageJSON(parsed));
      }
      const options: DeviceLookAvatar[] = [new DeviceLookAvatar(BUILTIN_ID, 'Mochi')];
      let thumbnailBytes = 0;
      for (const pack of packages) {
        if (!admitted()) return;
        const image = chooseDeviceLookAvatarFile(pack.avatarFiles, 64);
        if (!image || !image.file.toLowerCase().endsWith('.png')) continue;
        const path = this.cachePath(profileId, hubId, pack.id, pack.rev, image.file);
        if (!path) continue;
        let size = await this.cachedSize(path);
        if (!admitted()) return;
        const fetched = size < 0;
        if (fetched) {
          if (thumbnailBytes >= MAX_THUMBNAIL_BYTES) break;
          try { size = await this.fetchImage(client, repository, generation, scope, revision, pack, image.file, path); }
          catch (error) {
            if (!admitted()) return;
            if (error instanceof Error && error.message === 'request_updated') return;
            continue;
          }
        }
        if (size < 0 || size > MAX_AVATAR_BYTES) continue;
        if (thumbnailBytes + size > MAX_THUMBNAIL_BYTES) {
          if (fetched) { try { await fileIo.unlink(path); } catch (_) { } }
          break;
        }
        thumbnailBytes += size;
        const key = JSON.stringify([profileId, hubId, pack.id, pack.rev]);
        const infoJSON = infoJSONs.get(key) || '';
        if (!infoJSON) continue;
        const subtitle = pack.about || pack.subtitle;
        options.push(new DeviceLookAvatar(pack.id, pack.name, subtitle, path, pack.rev, profileId, hubId,
          image.file, infoJSON, pack, client.profile.name));
      }
      if (!admitted()) return;
      this.avatars = this.withSelected(options);
      if (packages.length && options.length === 1) this.error = 'device_look_avatar_unavailable';
      this.pictures++;
      this.changed();
    } catch (error) {
      if (!admitted()) return;
      const offline = await this.offlineOptions();
      if (!admitted()) return;
      this.error = error instanceof HttpFailure && error.status === 404 ? 'device_look_hub_unsupported' : 'device_look_list_failed';
      this.avatars = offline;
      this.changed();
    } finally {
      this.endBusy(busyToken);
      if (revision === this.bindRevision) { this.changed(); }
    }
  }

  /** Sets a device-wide avatar choice after its real image is already cached or safely downloaded. */
  async setAvatar(id: string): Promise<boolean> {
    if (!this.ready || this.busy) return false;
    if (id === BUILTIN_KEY) {
      return this.commitSelection(new DeviceLookAvatar(BUILTIN_ID, 'Mochi'), undefined, undefined);
    }
    const option = this.avatars.find((item: DeviceLookAvatar) => item.optionKey() === id && !item.isBuiltin());
    if (!option || !option.packageInfo || !option.file || !option.profileId || !option.hubId) return false;
    const startRevision = this.bindRevision;
    const ownerKey = JSON.stringify([option.profileId, option.hubId]);
    const startForgetEpoch = this.forgetEpochs.get(ownerKey) || 0;
    let path = option.imagePath;
    if (await this.cachedSize(path) < 0) {
      if (!this.ready || this.busy || this.bindRevision !== startRevision || (this.forgetEpochs.get(ownerKey) || 0) !== startForgetEpoch) return false;
      const client = this.boundClient;
      if (!client || !client.connected || client.demo || client.profile.id !== option.profileId || client.profile.hubId !== option.hubId) {
        this.error = 'device_look_connect_to_hub'; this.changed(); return false;
      }
      let repository: HubRepository;
      try { repository = client.repo(); } catch (_) { this.error = 'device_look_connect_to_hub'; this.changed(); return false; }
      const busyToken = this.beginBusy();
      const revision = this.bindRevision, generation = client.connectionGeneration(), scope = client.scope();
      try {
        path = this.cachePath(option.profileId, option.hubId, option.id, option.rev, option.file);
        if (!path) throw new Error('device_look_avatar_unavailable');
        await this.fetchImage(client, repository, generation, scope, revision, option.packageInfo, option.file, path);
        if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
      } catch (error) {
        this.endBusy(busyToken);
        if (revision === this.bindRevision) {
          this.error = error instanceof Error && error.message === 'request_updated' ? '' : 'device_look_download_failed';
          this.changed();
        }
        return false;
      }
      this.endBusy(busyToken);
    }
    if (this.bindRevision !== startRevision || (this.forgetEpochs.get(ownerKey) || 0) !== startForgetEpoch) return false;
    if (await this.cachedSize(path) < 0) {
      if (this.bindRevision === startRevision) { this.error = 'device_look_download_failed'; this.changed(); }
      return false;
    }
    if (this.bindRevision !== startRevision || (this.forgetEpochs.get(ownerKey) || 0) !== startForgetEpoch || !this.ready) return false;
    const selected = new DeviceLookAvatar(option.id, option.name, option.subtitle, path, option.rev,
      option.profileId, option.hubId, option.file, option.infoJSON, option.packageInfo, option.ownerName);
    return this.commitSelection(selected, undefined, undefined, undefined, undefined, startForgetEpoch);
  }

  /** Accent selection is independent of the current avatar and interface style. */
  async setAccent(id: string): Promise<boolean> {
    if (!this.ready || !validAccentId(id) || id === 'avatar' && !this.avatarColors && this.accentId !== 'avatar') return false;
    return this.commitSelection(undefined, id, undefined);
  }

  /** Row density is device-wide and is committed with the complete look record. */
  async setDensity(value: string): Promise<boolean> {
    if (!this.ready || !['standard', 'compact'].includes(value)) return false;
    return this.commitSelection(undefined, undefined, value);
  }

  get agentDisplay():string { return this.agentCompactList ? 'list' : this.agentRowStyle; }

  async setAgentDisplay(display:string):Promise<boolean> {
    if(!this.ready || !['avatar','compact','cards','list'].includes(display))return false;
    return this.commitSelection(undefined,undefined,undefined,undefined,display);
  }

  async setHapticsEnabled(on: boolean): Promise<boolean> {
    return this.setChatInteraction('ui.hapticsEnabled', on);
  }

  subscribeSidebarConversationTree(listener: (enabled: boolean) => void): () => void {
    this.sidebarConversationTreeListeners.add(listener);
    return (): void => { this.sidebarConversationTreeListeners.delete(listener); };
  }

  async setSidebarConversationTreeEnabled(enabled: boolean): Promise<boolean> {
    const store = this.storage;
    if (!this.ready || !store) return false;
    const revision = ++this.sidebarConversationTreeRevision;
    const task = this.commitTail.then(async (): Promise<boolean> => {
      if (enabled === this.savedSidebarConversationTree) return true;
      try {
        await store.put(SIDEBAR_CONVERSATION_TREE_KEY, String(enabled));
        this.savedSidebarConversationTree = enabled;
        this.error = '';
        return true;
      } catch (_) {
        if (revision === this.sidebarConversationTreeRevision) {
          this.publishSidebarConversationTree(this.savedSidebarConversationTree);
          this.error = 'device_look_storage_failed';
        }
        return false;
      }
    });
    this.commitTail = task.then(() => {}).catch(() => {});
    this.publishSidebarConversationTree(enabled);
    return task;
  }

  private publishSidebarConversationTree(enabled: boolean): void {
    if (enabled === this.sidebarConversationTreeEnabled) return;
    this.sidebarConversationTreeEnabled = enabled;
    this.sidebarConversationTreeListeners.forEach((listener: (enabled: boolean) => void) => listener(enabled));
  }

  subscribePhoneChatsEnabled(listener: (enabled: boolean) => void): () => void {
    this.phoneChatsListeners.add(listener);
    return (): void => { this.phoneChatsListeners.delete(listener); };
  }

  async setPhoneChatsEnabled(enabled: boolean): Promise<boolean> {
    const store = this.storage;
    if (!this.ready || !store) return false;
    const revision = ++this.phoneChatsRevision;
    const task = this.commitTail.then(async (): Promise<boolean> => {
      if (enabled === this.savedPhoneChatsEnabled) return true;
      try {
        await store.put(PHONE_CHATS_ENABLED_KEY, enabled ? '1' : '0');
        this.savedPhoneChatsEnabled = enabled;
        this.error = '';
        return true;
      } catch (_) {
        if (revision === this.phoneChatsRevision) {
          this.publishPhoneChatsEnabled(this.savedPhoneChatsEnabled);
          this.error = 'device_look_storage_failed';
        }
        return false;
      }
    });
    this.commitTail = task.then(() => {}).catch(() => {});
    this.publishPhoneChatsEnabled(enabled);
    return task;
  }

  private publishPhoneChatsEnabled(enabled: boolean): void {
    if (enabled === this.phoneChatsEnabled) return;
    this.phoneChatsEnabled = enabled;
    this.phoneChatsListeners.forEach((listener: (enabled: boolean) => void) => listener(enabled));
  }

  async readDevicePreference(key: string): Promise<string> {
    if (!this.storage || !key) return '';
    try { return await this.storage.get(key); }
    catch (_) { return ''; }
  }

  async writeDevicePreference(key: string, value: string): Promise<boolean> {
    const store = this.storage;
    if (!this.ready || !store || !key) return false;
    const task = this.commitTail.then(async (): Promise<boolean> => {
      try {
        await store.put(key, value);
        return true;
      } catch (_) {
        return false;
      }
    });
    this.commitTail = task.then(() => {}).catch(() => {});
    return task;
  }

  async setChatToolVisible(id: string, visible: boolean): Promise<boolean> {
    if (!this.ready) return false;
    const task = this.commitTail.then(async (): Promise<boolean> => {
      if (!this.storage) return false;
      const prior = this.hiddenChatTools;
      const hidden = prior.filter((key: string) => key !== id);
      if (!visible) hidden.push(id);
      this.hiddenChatTools = hidden;
      try {
        await this.storage.put(HIDDEN_CHAT_TOOLS_KEY, JSON.stringify({ hidden }));
        this.error = '';
        return true;
      } catch (_) {
        this.hiddenChatTools = prior;
        this.error = 'device_look_storage_failed';
        return false;
      }
    });
    this.commitTail = task.then(() => {}).catch(() => {});
    return task;
  }

  async setChatInteraction(key: string, value: boolean): Promise<boolean> {
    if (!this.ready || (key !== 'ui.composerGlow' && key !== 'ui.returnSends' && key !== 'ui.hapticsEnabled')) return false;
    const task = this.commitTail.then(async (): Promise<boolean> => {
      const store = this.storage;
      if (!store) return false;
      const prior = key === 'ui.composerGlow'
        ? this.composerGlow
        : key === 'ui.returnSends'
          ? this.returnSends
          : this.hapticsEnabled;
      if (prior === value) {
        if (key === 'ui.hapticsEnabled') Haptics.setEnabled(value);
        return true;
      }
      if (key === 'ui.composerGlow') this.composerGlow = value;
      else if (key === 'ui.returnSends') this.returnSends = value;
      else {
        this.hapticsEnabled = value;
        Haptics.setEnabled(value);
      }
      try {
        await store.put(key, String(value));
        this.error = '';
        return true;
      } catch (_) {
        if (key === 'ui.composerGlow') this.composerGlow = prior;
        else if (key === 'ui.returnSends') this.returnSends = prior;
        else {
          this.hapticsEnabled = prior;
          Haptics.setEnabled(prior);
        }
        this.error = 'device_look_storage_failed';
        return false;
      }
    });
    this.commitTail = task.then(() => {}).catch(() => {});
    return task;
  }

  async setPhoneNavigation(value:string):Promise<boolean> {
    if (!this.ready || !['separate','merged'].includes(value)) return false;
    return this.commitSelection(undefined,undefined,undefined,value);
  }

  accentOptions(): string[] {
    const options: string[] = ['style'];
    if (this.avatarColors || this.accentId === 'avatar') options.push('avatar');
    options.push('blue', 'coral', 'lavender', 'teal', 'lark');
    return options;
  }

  /** Root maps the light/dark colors into ArkUI WithTheme and native bubble tokens. */
  palette(style: string): DeviceLookPalette {
    return deviceLookPalette(this.accentId, style, this.avatarColors);
  }

  setChangeHandler(handler: (() => void) | undefined): void { this.changeHandler = handler; }

  /** Purges this forgotten Hub's unselected image copies while retaining the device-wide selected avatar. */
  async forgetHub(profileId: string, hubId: string): Promise<void> {
    if (!this.cacheRoot || !validDeviceLookOwner(profileId) || !validDeviceLookOwner(hubId)) return;
    const ownerRoot = this.cacheRoot + '/' + profileId + '/' + hubId;
    const ownerKey = JSON.stringify([profileId, hubId]);
    this.forgetEpochs.set(ownerKey, (this.forgetEpochs.get(ownerKey) || 0) + 1);
    const disconnect = this.boundClient?.profile.id === profileId && this.boundClient.profile.hubId === hubId;
    const disconnectRevision = disconnect ? ++this.bindRevision : -1;
    if (disconnect) { this.boundClient = undefined; this.clearBusy(); }
    await this.commitTail;
    const selected = this.selectedAvatar;
    const keepPath = !selected.isBuiltin() && selected.profileId === profileId && selected.hubId === hubId &&
      selected.imagePath.startsWith(ownerRoot + '/') && await this.cachedSize(selected.imagePath) > 0 ? selected.imagePath : '';
    try { await this.pruneCache(ownerRoot, keepPath); }
    catch (_) { this.error = 'device_look_cache_cleanup_failed'; this.changed(); throw new Error('device_look_cache_cleanup_failed'); }
    if (disconnect && this.bindRevision === disconnectRevision) {
      const offline = await this.offlineOptions();
      this.avatars = this.bindRevision === disconnectRevision ? offline : this.avatars.filter((avatar: DeviceLookAvatar) =>
        avatar.isBuiltin() || avatar.profileId !== profileId || avatar.hubId !== hubId || avatar.optionKey() === this.avatarKey);
    } else {
      this.avatars = this.avatars.filter((avatar: DeviceLookAvatar) =>
        avatar.isBuiltin() || avatar.profileId !== profileId || avatar.hubId !== hubId || avatar.optionKey() === this.avatarKey);
    }
    this.changed();
  }

  private changed(): void { this.changeHandler?.(); }

  private async offlineOptions(): Promise<DeviceLookAvatar[]> {
    const result: DeviceLookAvatar[] = [new DeviceLookAvatar(BUILTIN_ID, 'Mochi')];
    if (!this.selectedAvatar.isBuiltin() && this.selectedAvatar.imagePath && await this.cachedSize(this.selectedAvatar.imagePath) >= 0) result.push(this.selectedAvatar);
    return result;
  }

  private withSelected(values: DeviceLookAvatar[]): DeviceLookAvatar[] {
    const result = values.slice();
    if (!this.selectedAvatar.isBuiltin() && !result.some((item: DeviceLookAvatar) => item.optionKey() === this.selectedAvatar.optionKey())) result.push(this.selectedAvatar);
    return result;
  }

  private admits(client: ClientModel, repository: HubRepository, generation: number, scope: string, revision: number): boolean {
    if (revision !== this.bindRevision || client !== this.boundClient || !client.connected || client.demo ||
      this.boundPairing !== client.pairingRevision() || !client.owns(generation, scope)) return false;
    try { return client.repo() === repository; } catch (_) { return false; }
  }

  private cachePath(profileId: string, hubId: string, id: string, rev: string, file: string): string {
    if (!this.cacheRoot || !validDeviceLookOwner(profileId) || !validDeviceLookOwner(hubId) ||
      !validDeviceLookPackageId(id) || !validDeviceLookRev(rev) || !validDeviceLookFile(file) || !file.toLowerCase().endsWith('.png')) return '';
    return this.cacheRoot + '/' + profileId + '/' + hubId + '/' + id + '/' + rev + '/' + file;
  }

  private async cachedSize(path: string): Promise<number> {
    if (!path || !this.cacheRoot || !path.startsWith(this.cacheRoot + '/')) return -1;
    try {
      const size = (await fileIo.stat(path)).size;
      return typeof size === 'number' && size > 0 && size <= MAX_AVATAR_BYTES ? size : -1;
    } catch (_) { return -1; }
  }

  private async pruneCache(path: string, keepPath: string): Promise<void> {
    if (path === keepPath) return;
    try {
      if (!(await fileIo.stat(path)).isDirectory()) { await fileIo.unlink(path); return; }
    } catch (error) { if ((error as BusinessError).code === 13900002) return; throw error as Error; }
    for (const name of await fileIo.listFile(path)) {
      if (!name || name === '.' || name === '..' || name.includes('/') || name.includes('\\')) throw new Error('device_look_cache_cleanup_failed');
      const child = path + '/' + name;
      if (keepPath && (keepPath === child || keepPath.startsWith(child + '/'))) await this.pruneCache(child, keepPath);
      else await this.pruneCache(child, '');
    }
    if (!keepPath || !keepPath.startsWith(path + '/')) await fileIo.rmdir(path);
  }

  private async fetchImage(client: ClientModel, repository: HubRepository, generation: number,
    scope: string, revision: number, pack: DeviceLookPackage, file: string, destination: string): Promise<number> {
    if (!validDeviceLookFile(file) || !file.toLowerCase().endsWith('.png') || pack.bytes > DEVICE_LOOK_MAX_PACKAGE_BYTES) throw new Error('device_look_avatar_unavailable');
    if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
    const encodedFile = file.split('/').map((part: string) => encodeURIComponent(part)).join('/');
    const path = '/api/v1/personas/' + encodeURIComponent(pack.id) + '/' + encodedFile + '?rev=' + encodeURIComponent(pack.rev);
    const response = await repository.transport.requestBytes(path);
    if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
    const bytes = new Uint8Array(response.data);
    if (!response.contentType.toLowerCase().startsWith('image/png') || bytes.length < 24 || bytes.length > MAX_AVATAR_BYTES ||
      bytes[0] !== 137 || bytes[1] !== 80 || bytes[2] !== 78 || bytes[3] !== 71 || bytes[4] !== 13 || bytes[5] !== 10 ||
      bytes[6] !== 26 || bytes[7] !== 10 || bytes[12] !== 73 || bytes[13] !== 72 || bytes[14] !== 68 || bytes[15] !== 82) {
      throw new Error('device_look_avatar_invalid');
    }
    const width = bytes[16] * 16777216 + bytes[17] * 65536 + bytes[18] * 256 + bytes[19];
    const height = bytes[20] * 16777216 + bytes[21] * 65536 + bytes[22] * 256 + bytes[23];
    if (!width || !height || width > 4096 || height > 4096 || width * height > 16000000) throw new Error('device_look_avatar_invalid');
    let source: image.ImageSource | undefined, pixels: image.PixelMap | undefined;
    try {
      source = image.createImageSource(response.data);
      const info = await source.getImageInfo();
      if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
      if (info.size.width !== width || info.size.height !== height) throw new Error('device_look_avatar_invalid');
      const scale = Math.min(1, 256 / Math.max(width, height));
      pixels = await source.createPixelMap({ desiredSize: { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) } });
      if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
    } finally { await pixels?.release().catch(() => {}); await source?.release().catch(() => {}); }
    const slash = destination.lastIndexOf('/');
    if (slash <= 0 || !destination.startsWith(this.cacheRoot + '/')) throw new Error('device_look_avatar_unavailable');
    const directory = destination.slice(0, slash);
    try { await fileIo.stat(directory); } catch (_) { await fileIo.mkdir(directory, true); }
    if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
    const temporary = destination + '.part-' + String(++this.fileSequence);
    const output = await fileIo.open(temporary, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
    let openFd: number = output.fd;
    try {
      if (await fileIo.write(openFd, response.data) !== bytes.length) throw new Error('device_look_cache_failed');
      await fileIo.fsync(openFd);
      const closingFd = openFd;
      openFd = -1;
      await fileIo.close(closingFd);
      if (!this.admits(client, repository, generation, scope, revision)) throw new Error('request_updated');
      await fileIo.rename(temporary, destination);
    } catch (error) {
      if (openFd >= 0) {
        const closingFd = openFd;
        openFd = -1;
        try { await fileIo.close(closingFd); } catch (closeErr) {
          const code = closeErr ? (closeErr as Object as Record<string, Object>)['code'] : undefined;
          console.warn('cleanup:device_look_close', typeof code === 'number' ? code : 0);
        }
      }
      try { await fileIo.unlink(temporary); } catch (_) { }
      throw error as Error;
    }
    this.pictures++;
    return bytes.length;
  }

  private async restore(): Promise<void> {
    if (!this.storage) return;
    const raw = await this.storage.get(STORAGE_KEY);
    if (!raw || raw.length > 256 * 1024) return;
    try {
      const saved = Wire.record(JSON.parse(raw) as Object);
      const accent = Wire.text(saved, 'accentId', 'style');
      this.accentId = validAccentId(accent) ? accent : 'style';
      this.phoneNavigation = Wire.text(saved,'phoneNavigation') === 'merged' ? 'merged' : 'separate';
      const rowStyle=Wire.text(saved,'agents.rowStyle','avatar');
      this.agentRowStyle=['compact','cards'].includes(rowStyle)?rowStyle:'avatar';
      this.agentCompactList=Wire.bool(saved,'dev.compact');
      const density = Wire.text(saved, 'density', 'standard');
      this.density = density === 'compact' ? 'compact' : 'standard';
      const id = Wire.text(saved, 'avatarId', BUILTIN_ID);
      if (id === BUILTIN_ID) return;
      const profileId = Wire.text(saved, 'profileId'), hubId = Wire.text(saved, 'hubId'), rev = Wire.text(saved, 'rev');
      const file = Wire.text(saved, 'file'), infoJSON = Wire.text(saved, 'infoJSON');
      if (!infoJSON || infoJSON.length > 128 * 1024) return;
      const pkg = parseDeviceLookPackage(JSON.parse(infoJSON) as Object);
      if (!pkg || pkg.id !== id || pkg.rev !== rev) return;
      const path = this.cachePath(profileId, hubId, id, rev, file);
      if (!path || await this.cachedSize(path) < 0) return;
      this.selectedAvatar = new DeviceLookAvatar(id, pkg.name, pkg.about || pkg.subtitle, path, rev,
        profileId, hubId, file, infoJSON, pkg, Wire.text(saved, 'ownerName'));
      this.avatars = await this.offlineOptions();
    } catch (_) { this.selectedAvatar = new DeviceLookAvatar(BUILTIN_ID, 'Mochi'); }
  }

  private selectionJSON(selected: DeviceLookAvatar, accent: string, density: string, navigation: string = this.phoneNavigation,
    agentRowStyle:string=this.agentRowStyle,agentCompactList:boolean=this.agentCompactList): string {
    const data = Wire.payload(['version', 'avatarId', 'accentId', 'density', 'profileId', 'hubId', 'rev', 'file', 'infoJSON', 'ownerName'],
      [1, selected.id, accent, density, selected.profileId, selected.hubId, selected.rev, selected.file, selected.infoJSON, selected.ownerName]);
    if (navigation === 'merged') data['phoneNavigation'] = navigation;
    if(agentRowStyle!=='avatar')data['agents.rowStyle']=agentRowStyle;
    if(agentCompactList)data['dev.compact']=true;
    return JSON.stringify(data);
  }

  private async commitSelection(avatar: DeviceLookAvatar | undefined, accent: string | undefined, density: string | undefined, navigation?:string,display?:string, expectedForgetEpoch?: number): Promise<boolean> {
    if (!this.ready) return false;
    const ownerKey = avatar && !avatar.isBuiltin() ? JSON.stringify([avatar.profileId, avatar.hubId]) : '';
    const epoch = expectedForgetEpoch !== undefined ? expectedForgetEpoch : (this.forgetEpochs.get(ownerKey) || 0);
    let committed = false;
    const task = this.commitTail.then(async (): Promise<void> => {
      const store = this.storage;
      if (!store) { this.error = 'device_look_storage_failed'; this.changed(); return; }
      const next = avatar || this.selectedAvatar, color = accent === undefined ? this.accentId : accent;
      const nextDensity = density === undefined ? this.density : density;
      const nextNavigation = navigation || this.phoneNavigation;
      const nextRowStyle=!display||display==='list'?this.agentRowStyle:display;
      const nextList=display===undefined?this.agentCompactList:display==='list';
      const epochValid = (): boolean => !avatar || avatar.isBuiltin() || (this.forgetEpochs.get(ownerKey) || 0) === epoch;
      const current = async (): Promise<boolean> => {
        if (!avatar || avatar.isBuiltin()) return true;
        if (!epochValid()) return false;
        const size = await this.cachedSize(avatar.imagePath);
        return size > 0 && epochValid();
      };
      if (!(await current()) || !epochValid()) return;
      if (next.optionKey() === this.avatarKey && color === this.accentId && nextDensity === this.density && nextNavigation === this.phoneNavigation && nextRowStyle===this.agentRowStyle && nextList===this.agentCompactList) { committed = true; return; }
      if (color === 'avatar' && !next.packageInfo?.colors && this.accentId !== 'avatar') return;
      const previous = this.selectionJSON(this.selectedAvatar, this.accentId, this.density);
      try {
        await store.put(STORAGE_KEY, this.selectionJSON(next, color, nextDensity,nextNavigation,nextRowStyle,nextList));
        if (!(await current()) || !epochValid()) { await store.put(STORAGE_KEY, previous); return; }
        this.selectedAvatar = next; this.accentId = color; this.density = nextDensity; this.phoneNavigation = nextNavigation;
        this.agentRowStyle=nextRowStyle;this.agentCompactList=nextList;this.error = ''; committed = true;
        this.avatars = this.withSelected(this.avatars); this.changed();
      } catch (_) { this.error = 'device_look_storage_failed'; this.changed(); }
    });
    this.commitTail = task.catch(() => {}); await task; return committed;
  }
}

export const deviceLook: DeviceLook = new DeviceLook();
