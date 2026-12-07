import { LengthMetrics } from '@kit.ArkUI';
import type {
  TasksKernelInboxFollow,
  TasksKernelInboxFollowTarget,
  TasksKernelInboxLinkGovernance,
  TasksKernelLinkedTask,
  TasksKernelSessionTarget
} from '../core/TasksKernel';
import {
  coreTaskPhaseLabelKey,
  coreTaskPhaseTone,
  isSuggestedLinkedTask,
  partitionInboxLinkedTasks,
  resolveInboxTaskLinkGovernance,
  resolveInboxTaskSessionTarget,
  taskProgressStateLabelKey,
  taskProgressStateTone
} from '../core/TasksKernel';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaStatusPill } from '../design/NormalizedPrimitives';
import type { PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { InboxWorkspace } from '../models/InboxWorkspace';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function formatInboxFollowCheckAt(iso: string): string {
  const clean = (iso || '').trim();
  if (!clean) return '';
  const stamp = Date.parse(clean);
  if (!Number.isFinite(stamp)) return clean;
  const dt = new Date(stamp);
  if (dt.getFullYear() < 1970) return '';
  const hh = String(dt.getHours()).padStart(2, '0');
  const mm = String(dt.getMinutes()).padStart(2, '0');
  const now = new Date();
  if (
    dt.getFullYear() === now.getFullYear() &&
    dt.getMonth() === now.getMonth() &&
    dt.getDate() === now.getDate()
  ) {
    return hh + ':' + mm;
  }
  const mon = String(dt.getMonth() + 1).padStart(2, '0');
  const day = String(dt.getDate()).padStart(2, '0');
  return mon + '-' + day + ' ' + hh + ':' + mm;
}

/**
 * Detail projection for Inbox linked tasks (confirmed progress + Leader session deep link +
 * suggested candidates + TaskInboxRoutes governance) and Stage 2 structured `follow` wait target.
 */
@ComponentV2
export struct InboxLinkedTasksCard {
  @Require @Param workspace: InboxWorkspace;
  @Param compact: boolean = false;
  @Event onOpenTask: (taskId: string, title: string) => void = (_taskId: string, _title: string) => {};
  @Event onOpenLeaderSession: (task: TasksKernelLinkedTask, target: TasksKernelSessionTarget) => void =
    (_task: TasksKernelLinkedTask, _target: TasksKernelSessionTarget) => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private confirmedTasks(): TasksKernelLinkedTask[] {
    return partitionInboxLinkedTasks(this.workspace.detailLinkedTasks).confirmed;
  }

  private suggestedTasks(): TasksKernelLinkedTask[] {
    return partitionInboxLinkedTasks(this.workspace.detailLinkedTasks).suggested;
  }

  private canGovern(): boolean {
    return this.workspace.canGovernLinkedTasks();
  }

  private taskGovernance(task: TasksKernelLinkedTask): TasksKernelInboxLinkGovernance {
    return resolveInboxTaskLinkGovernance(task, this.canGovern());
  }

  private hasActiveFollow(): boolean {
    return this.workspace.isDetailWaiting() && this.workspace.detailFollow !== undefined;
  }

  private displayTaskLinkError(raw: string): string {
    const clean = (raw || '').trim();
    if (!clean) return '';
    return tr(clean);
  }

  private confirmedTaskRenderKey(task: TasksKernelLinkedTask): string {
    const canGov = this.canGovern() ? '1' : '0';
    const busy = this.workspace.isTaskLinkBusy(task.id) ? '1' : '0';
    return [
      'c',
      task.id,
      task.link_state,
      task.title,
      task.phase,
      task.progress_state || '',
      task.status_line,
      task.progress_summary,
      task.progress_on,
      task.leader_name,
      task.leader_machine_id,
      task.leader_session_id,
      task.via,
      task.binding_id,
      task.following ? '1' : '0',
      canGov,
      busy
    ].join('\u001f');
  }

  private suggestedTaskRenderKey(task: TasksKernelLinkedTask): string {
    const canGov = this.canGovern() ? '1' : '0';
    const busy = this.workspace.isTaskLinkBusy(task.id) ? '1' : '0';
    return [
      's',
      task.id,
      task.link_state,
      task.title,
      task.phase,
      task.via,
      task.binding_id,
      canGov,
      busy
    ].join('\u001f');
  }

  private followSummaryText(
    follow: TasksKernelInboxFollow,
    target: TasksKernelInboxFollowTarget | undefined
  ): string {
    if (target) {
      if (target.kind === 'task') {
        return tr('inbox_follow_waiting_task').replace('{target}', target.label);
      }
      return tr('inbox_follow_waiting_external').replace('{target}', target.label);
    }
    if (follow.who) {
      return tr('inbox_follow_waiting_who').replace('{who}', follow.who);
    }
    return tr('inbox_follow_waiting_anyone');
  }

  private badgeToneForTask(task: TasksKernelLinkedTask): PersonaStatusTone {
    const progressKey = taskProgressStateLabelKey(task.progress_state);
    if (progressKey) {
      return taskProgressStateTone(task.progress_state);
    }
    return coreTaskPhaseTone(task.phase);
  }

  private badgeLabelForTask(task: TasksKernelLinkedTask): string {
    const progressKey = taskProgressStateLabelKey(task.progress_state);
    if (progressKey) {
      return tr(progressKey);
    }
    return tr(coreTaskPhaseLabelKey(task.phase));
  }

  private leaderLabel(target: TasksKernelSessionTarget): string {
    if (target.leaderName) {
      return tr('inbox_linked_task_leader_prefix').replace('{name}', target.leaderName);
    }
    return tr('inbox_linked_task_open_leader');
  }

  private leaderButtonLabel(task: TasksKernelLinkedTask): string {
    const target = resolveInboxTaskSessionTarget(task);
    return target ? this.leaderLabel(target) : tr('inbox_linked_task_open_leader');
  }

  private followMetaText(follow: TasksKernelInboxFollow): string {
    const parts: string[] = [];
    const formatted = formatInboxFollowCheckAt(follow.check_at);
    if (formatted) {
      parts.push(tr('inbox_follow_check_at').replace('{time}', formatted));
    }
    const detail = follow.note || follow.next;
    if (detail) {
      parts.push(detail);
    }
    return parts.join(' · ');
  }

  private async handleConfirm(task: TasksKernelLinkedTask): Promise<void> {
    Haptics.tap();
    const ok = await this.workspace.confirmLinkedTask(task.id);
    if (ok) {
      Haptics.success();
      toastCenter.success(tr('inbox_linked_task_confirmed_toast').replace('{title}', task.title || task.id));
    }
  }

  private async handleUnlinkOrDismiss(task: TasksKernelLinkedTask): Promise<void> {
    Haptics.tap();
    const isEntityStop = task.via === 'entity' && task.binding_id.length > 0;
    const isSuggested = isSuggestedLinkedTask(task);
    const ok = await this.workspace.unlinkLinkedTask(task);
    if (ok) {
      Haptics.success();
      const key = isEntityStop
        ? 'inbox_linked_task_stopped_following_toast'
        : isSuggested
          ? 'inbox_linked_task_dismissed_toast'
          : 'inbox_linked_task_unlinked_toast';
      toastCenter.info(tr(key));
    }
  }

  @Builder followCard(follow: TasksKernelInboxFollow) {
    Column({ space: Tokens.spaceXs }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph(Symbols.waiting)
          .fontSize('15vp')
          .fontColor([Colors.working])
        Text(this.followSummaryText(follow, this.workspace.detailFollowTarget()))
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.workspace.detailFollowTarget()?.kind === 'task' ? Colors.link : Colors.ink)
          .layoutWeight(1)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        if (this.workspace.detailFollowTarget()?.kind === 'task') {
          SymbolGlyph(Symbols.expand)
            .fontSize('12vp')
            .fontColor([Colors.tertiary])
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      if (this.followMetaText(follow)) {
        Text(this.followMetaText(follow))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .alignItems(HorizontalAlign.Start)
    .backgroundColor(Colors.workingWash)
    .borderRadius(PhoneStyle.cardRadius)
    .onClick(() => {
      const target = this.workspace.detailFollowTarget();
      if (target && target.kind === 'task' && target.taskId) {
        Haptics.tap();
        this.onOpenTask(target.taskId, target.label);
      }
    })
    .id('inbox.detail.follow')
  }

  @Builder confirmedTaskItem(task: TasksKernelLinkedTask) {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        Text(task.title || task.id)
          .fontSize(Tokens.typeSize('bodyUi', this.compact))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .layoutWeight(1)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .onClick(() => {
            Haptics.tap();
            this.onOpenTask(task.id, task.title || task.id);
          })
          .id('inbox.linked_task.title.' + task.id)
        PersonaStatusPill({
          tone: this.badgeToneForTask(task),
          label: this.badgeLabelForTask(task),
          identity: 'inbox.linked_task.phase.' + task.id
        })
      }
      .width('100%')
      .alignItems(VerticalAlign.Top)

      if (task.status_line || task.progress_summary) {
        Text(task.status_line || task.progress_summary)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.compact))
          .fontColor(Colors.ink)
          .width('100%')
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .id('inbox.linked_task.status.' + task.id)
      }

      if (task.progress_on && (!task.status_line || !task.status_line.includes(task.progress_on))) {
        Text(task.progress_on)
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }

      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
        if (task.following) {
          PersonaStatusPill({
            tone: 'neutral',
            label: tr('inbox_linked_task_following'),
            identity: 'inbox.linked_task.following.' + task.id
          })
        }
        if (resolveInboxTaskSessionTarget(task)) {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph(Symbols.agent)
                .fontSize('13vp')
                .fontColor([Colors.link])
              Text(this.leaderButtonLabel(task))
                .fontSize(Tokens.typeSize('caption', this.compact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.link)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
              SymbolGlyph(Symbols.expand)
                .fontSize('11vp')
                .fontColor([Colors.link])
            }
          }
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.selection)
          .onClick(() => {
            const target = resolveInboxTaskSessionTarget(task);
            if (target) {
              Haptics.tap();
              this.onOpenLeaderSession(task, target);
            }
          })
          .id('inbox.linked_task.leader.' + task.id)
        } else if (task.leader_name) {
          PersonaStatusPill({
            tone: 'ai',
            label: tr('inbox_linked_task_leader_prefix').replace('{name}', task.leader_name),
            symbol: Symbols.agent,
            identity: 'inbox.linked_task.leader_badge.' + task.id
          })
        }

        if (this.taskGovernance(task).canUnlink) {
          Button(tr('inbox_linked_task_unlink'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(!this.workspace.isTaskLinkBusy(task.id))
            .onClick(() => { void this.handleUnlinkOrDismiss(task); })
            .id('inbox.linked_task.unlink.' + task.id)
        }
        if (this.taskGovernance(task).canStopFollowing) {
          Button(tr('inbox_linked_task_stop_following'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(!this.workspace.isTaskLinkBusy(task.id))
            .onClick(() => { void this.handleUnlinkOrDismiss(task); })
            .id('inbox.linked_task.stop_following.' + task.id)
        }
      }
      .width('100%')
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .alignItems(HorizontalAlign.Start)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .id('inbox.linked_task.confirmed.' + task.id)
  }

  @Builder suggestedTaskItem(task: TasksKernelLinkedTask) {
    Column({ space: Tokens.spaceS }) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
        PersonaStatusPill({
          tone: 'working',
          label: tr('inbox_linked_task_suggested_badge'),
          identity: 'inbox.linked_task.suggested_pill.' + task.id
        })
        Text(task.title || task.id)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .onClick(() => {
            Haptics.tap();
            this.onOpenTask(task.id, task.title || task.id);
          })
          .id('inbox.linked_task.suggested_title.' + task.id)
      }
      .width('100%')

      if (this.taskGovernance(task).canConfirm || this.taskGovernance(task).canDismiss) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          if (this.taskGovernance(task).canConfirm) {
            Button(tr('inbox_linked_task_confirm'))
              .attributeModifier(ButtonStyles.secondary)
              .enabled(!this.workspace.isTaskLinkBusy(task.id))
              .onClick(() => { void this.handleConfirm(task); })
              .id('inbox.linked_task.confirm.' + task.id)
          }
          if (this.taskGovernance(task).canDismiss) {
            Button(tr('inbox_linked_task_dismiss'))
              .attributeModifier(ButtonStyles.quiet)
              .enabled(!this.workspace.isTaskLinkBusy(task.id))
              .onClick(() => { void this.handleUnlinkOrDismiss(task); })
              .id('inbox.linked_task.dismiss.' + task.id)
          }
        }
        .width('100%')
      }
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .alignItems(HorizontalAlign.Start)
    .backgroundColor(Colors.control)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(1),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius,
      style: BorderStyle.Dashed
    })
    .id('inbox.linked_task.suggested.' + task.id)
  }

  build() {
    if (
      this.hasActiveFollow() ||
      this.confirmedTasks().length > 0 ||
      this.suggestedTasks().length > 0 ||
      !!this.workspace.taskLinkError
    ) {
      Column({ space: Tokens.spaceS }) {
        if (this.hasActiveFollow() && this.workspace.detailFollow) {
          this.followCard(this.workspace.detailFollow)
        }

        if (this.confirmedTasks().length > 0) {
          PersonaSectionLabel({
            text: tr('inbox_linked_tasks_heading'),
            trailing: String(this.confirmedTasks().length)
          })
          ForEach(
            this.confirmedTasks(),
            (task: TasksKernelLinkedTask) => { this.confirmedTaskItem(task); },
            (task: TasksKernelLinkedTask) => this.confirmedTaskRenderKey(task)
          )
        }

        if (this.suggestedTasks().length > 0) {
          PersonaSectionLabel({
            text: tr('inbox_linked_tasks_suggested_heading'),
            trailing: String(this.suggestedTasks().length)
          })
          ForEach(
            this.suggestedTasks(),
            (task: TasksKernelLinkedTask) => { this.suggestedTaskItem(task); },
            (task: TasksKernelLinkedTask) => this.suggestedTaskRenderKey(task)
          )
        }

        if (this.workspace.taskLinkError) {
          Text(this.displayTaskLinkError(this.workspace.taskLinkError))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
            .id('inbox.linked_task.error')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('inbox.detail.linked_tasks')
    }
  }
}
