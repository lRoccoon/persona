// "Devices": every device credential the hub issued (phones, watches, browsers, persona-links), sharing owner enrollment,
// revoking one, and a pairing QR code for a new phone. On a member hub the center manages them all (409 member_hub): this page says so.
import { t } from "../../i18n";
import { tRich } from "../../i18n/rich";
import { useEffect, useState } from "react";
import { ago } from "../../lib/format";
import { Button, Dialog, toast, useNow } from "../../ui/atoms";
import { adminApi, AdminError, createOwnerSubject, enrollDeviceOwner, errorText, getDeviceOwner, getOwnerSubjects, withdrawDeviceOwner } from "../api";
import { AdminIcon, type AdminIconName } from "../icons";
import { activeDevices, centerName, countdown, dateTime, deviceKindLabel, deviceSharingState, isOrdinaryOwnerCredential, roleLabel } from "../logic";
import type { Device, DeviceOwnerBinding, OwnerSubject, PhonePair } from "../types";
import { devDialog, navigate } from "../router";
import { useShared } from "../store";
import { Card, ConfirmButton, CopyValue, EmptyState, ErrorBox, Field, Loader, Notice, PageHeader, Qr, Tag, useLoad } from "../parts";
import { PasswordLoginSettings } from "./PasswordLogin";

const KIND_ICON: Record<string, AdminIconName> = { phone: "phone", watch: "pulse", link: "link", web: "web", other: "web" };
const CREATE_OWNER_REASON = "Created owner subject from hub admin Devices page";
const ENROLL_DEVICE_REASON = "Enrolled device for sharing from hub admin Devices page";
const WITHDRAW_DEVICE_REASON = "Withdrew device sharing enrollment from hub admin Devices page";
const NEW_SUBJECT_OPTION = "__new__";

interface DevicesData {
  devices: Device[];
  subjects: OwnerSubject[];
  sharingAvailable: boolean;
}

async function loadDevicesData(): Promise<DevicesData> {
  const [devicesRes, subjectsRes] = await Promise.all([
    adminApi<{ devices: Device[] }>("/devices"),
    getOwnerSubjects().then(
      (subjects) => ({ ok: true as const, subjects }),
      (e: unknown) => {
        if (e instanceof AdminError && (e.code === "authority_unavailable" || e.status === 404 || e.status === 503)) {
          return { ok: false as const, subjects: [] as OwnerSubject[] };
        }
        throw e;
      },
    ),
  ]);
  let devices = activeDevices(devicesRes.devices ?? []);
  if (subjectsRes.ok && devices.some((d) => !d.sharing_owner && isOrdinaryOwnerCredential(d.role, d.kind))) {
    devices = await Promise.all(
      devices.map(async (d) => {
        if (d.sharing_owner || !isOrdinaryOwnerCredential(d.role, d.kind)) return d;
        try {
          const b = await getDeviceOwner(d.id);
          const ownerSubject = b.owner_subject ?? null;
          const revoked = Boolean(b.revoked);
          return {
            ...d,
            sharing_owner: {
              owner_subject: ownerSubject,
              binding_revision: b.binding_revision ?? 0,
              revoked,
              enrollable: !ownerSubject && !revoked,
            },
          };
        } catch {
          return d;
        }
      }),
    );
  }
  return { devices, subjects: subjectsRes.subjects, sharingAvailable: subjectsRes.ok };
}

export function Devices() {
  const { data, error, loading, reload, set } = useLoad(loadDevicesData);
  const [pairing, setPairing] = useState(() => devDialog() === "pair");
  const [enrolling, setEnrolling] = useState<{ device: Device; revision: number } | null>(null);
  const [withdrawing, setWithdrawing] = useState<{ device: Device; revision: number } | null>(null);
  const [devOpened, setDevOpened] = useState(false);
  const { mesh } = useShared();
  const refused = error instanceof AdminError && error.code === "member_hub";
  const member = refused || mesh?.role === "member";

  useEffect(() => {
    if (!data || devOpened) return;
    setDevOpened(true);
    if (devDialog() === "enroll" && data.sharingAvailable) {
      const target = data.devices.find((d) => deviceSharingState(d, data.subjects).kind === "enrollable");
      if (target) {
        const st = deviceSharingState(target, data.subjects);
        if (st.kind === "enrollable") setEnrolling({ device: target, revision: st.revision });
      }
    }
  }, [data, devOpened]);

  const removeDevice = (id: string) =>
    set((cur) => (cur ? { ...cur, devices: cur.devices.filter((x) => x.id !== id) } : cur));

  const addSubject = (subject: OwnerSubject) =>
    set((cur) => {
      if (!cur || cur.subjects.some((s) => s.owner_subject === subject.owner_subject)) return cur;
      return { ...cur, subjects: [...cur.subjects, subject] };
    });

  const applyBinding = (deviceId: string, binding: DeviceOwnerBinding) =>
    set((cur) => {
      if (!cur) return cur;
      return {
        ...cur,
        devices: cur.devices.map((d) =>
          d.id === deviceId
            ? {
                ...d,
                sharing_owner: {
                  owner_subject: binding.owner_subject,
                  binding_revision: binding.binding_revision,
                  revoked: binding.revoked,
                  enrollable: !binding.owner_subject && !binding.revoked,
                },
              }
            : d,
        ),
      };
    });

  return (
    <>
      <PageHeader
        title={t("admin-nav.devices")}
        subtitle={t("admin-pages-devices.subtitle")}
        right={
          !member && (
            <Button tone="primary" onClick={() => setPairing(true)}>
              <AdminIcon name="qr" size={13} />
              {t("admin-pages-devices.pair_phone")}
            </Button>
          )
        }
      />
      {!member && <PasswordLoginSettings />}
      {member && (refused || !data) ? (
        <Card>
          <EmptyState icon="mesh" title={mesh?.role === "member" ? t("admin-pages-devices.managed_by_named", { name: centerName(mesh) }) : t("admin-pages-devices.managed_by_primary")}>
            {t("admin-pages-devices.member_detail")}
          </EmptyState>
        </Card>
      ) : !data ? (
        loading ? <Loader /> : <ErrorBox error={error} onRetry={reload} />
      ) : (
        <>
          <Notice
            tone="gray"
            icon="info"
            title={t("admin-pages-devices.sharing_note_title")}
            action={
              <Button
                size="sm"
                tone="quiet"
                onClick={() => {
                  history.pushState(null, "", "/admin/sharing?tab=claim");
                  navigate("sharing");
                }}
              >
                {t("admin-pages-sharing.tab_claim")}
              </Button>
            }
          >
            {t("admin-pages-devices.sharing_note_body")}
          </Notice>
          {!data.sharingAvailable && (
            <Notice tone="orange" icon="alert" title={t("admin-pages-devices.sharing_unavailable_notice")} />
          )}
          <Card title={t("admin-pages-devices.credentials", { count: data.devices.length })} footer={t("admin-pages-devices.footer")}>
            {data.devices.length === 0 ? (
              <EmptyState icon="phone" title={t("admin-pages-devices.empty_title")} action={<Button onClick={() => setPairing(true)}>{t("admin-pages-devices.pair_phone")}</Button>}>
                {t("admin-pages-devices.empty_detail")}
              </EmptyState>
            ) : (
              data.devices.map((d) => (
                <DeviceRow
                  key={d.id}
                  d={d}
                  subjects={data.subjects}
                  sharingAvailable={data.sharingAvailable}
                  onEnroll={(revision) => setEnrolling({ device: d, revision })}
                  onWithdraw={(revision) => setWithdrawing({ device: d, revision })}
                  onRevoked={() => removeDevice(d.id)}
                />
              ))
            )}
          </Card>
        </>
      )}
      <PairPhone open={pairing} onClose={() => (setPairing(false), reload())} />
      <EnrollDialog
        target={enrolling}
        subjects={data?.subjects ?? []}
        onClose={() => setEnrolling(null)}
        onSubjectCreated={addSubject}
        onEnrolled={(deviceId, binding) => {
          applyBinding(deviceId, binding);
          setEnrolling(null);
        }}
      />
      <WithdrawDialog
        target={withdrawing}
        onClose={() => setWithdrawing(null)}
        onWithdrawn={(deviceId) => {
          removeDevice(deviceId);
          setWithdrawing(null);
        }}
      />
    </>
  );
}

function DeviceRow({
  d,
  subjects,
  sharingAvailable,
  onEnroll,
  onWithdraw,
  onRevoked,
}: {
  d: Device;
  subjects: OwnerSubject[];
  sharingAvailable: boolean;
  onEnroll: (revision: number) => void;
  onWithdraw: (revision: number) => void;
  onRevoked: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const sharing = sharingAvailable ? deviceSharingState(d, subjects) : null;
  const revoke = async () => {
    setBusy(true);
    try {
      await adminApi(`/devices/${encodeURIComponent(d.id)}`, "DELETE");
      toast(t("admin-pages-devices.revoked", { name: d.name }), "ok");
      onRevoked();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
      <span className="flex size-9 shrink-0 items-center justify-center rounded-[10px] bg-inset text-ink-2 shadow-hairline">
        <AdminIcon name={KIND_ICON[d.kind] ?? "key"} size={16} />
      </span>
      <div className="min-w-[180px] flex-1">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-[13.5px] font-medium text-ink">{d.name}</span>
          <Tag tone={d.role === "full" ? "accent" : "gray"}>{roleLabel(d.role)}</Tag>
          {sharing?.kind === "enrolled" && (
            <>
              <Tag tone="green">
                {sharing.ownerLabel
                  ? t("admin-pages-devices.sharing_enrolled_named", { owner: sharing.ownerLabel })
                  : t("admin-pages-devices.sharing_enrolled")}
              </Tag>
              {sharing.autoEnrolled && <Tag tone="gray">{t("admin-pages-devices.sharing_auto_enrolled")}</Tag>}
            </>
          )}
          {sharing?.kind === "enrollable" && <Tag tone="gray">{t("admin-pages-devices.sharing_not_enrolled")}</Tag>}
          {sharing?.kind === "ineligible" && <Tag tone="gray">{t("admin-pages-devices.sharing_ineligible")}</Tag>}
        </div>
        <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-[11.5px] text-ink-3">
          <span className="whitespace-nowrap">{deviceKindLabel(d.kind)}</span>
          {d.machine_id && (
            <>
              <span>·</span>
              <span className="whitespace-nowrap">{tRich("admin-pages-devices.bound_to", { machine: <span className="font-mono text-ink-2">{d.machine_id}</span> })}</span>
            </>
          )}
          <span>·</span>
          <span className="whitespace-nowrap">{d.last_seen ? t("admin-pages-devices.used_ago", { ago: ago(d.last_seen) }) : t("admin-pages-devices.never_used")}</span>
          {d.created_at && (
            <>
              <span className="hidden sm:inline">·</span>
              <span className="hidden whitespace-nowrap sm:inline">{t("admin-pages-devices.paired_at", { time: dateTime(d.created_at) })}</span>
            </>
          )}
          {sharing?.kind === "enrolled" && sharing.autoEnrolled && sharing.approvedByDeviceName && (
            <>
              <span>·</span>
              <span className="whitespace-nowrap">
                {t("admin-pages-devices.sharing_auto_enrolled_by", { device: sharing.approvedByDeviceName })}
              </span>
            </>
          )}
        </div>
        {sharing?.kind === "ineligible" && (
          <div className="mt-1 text-submeta leading-relaxed text-ink-3">{sharing.reasonText}</div>
        )}
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        {sharing?.kind === "enrollable" && (
          <Button size="sm" onClick={() => onEnroll(sharing.revision)}>
            {t("admin-pages-devices.sharing_allow")}
          </Button>
        )}
        {sharing?.kind === "enrolled" && (
          <Button tone="quiet" size="sm" onClick={() => onWithdraw(sharing.revision)}>
            {t("admin-pages-devices.sharing_withdraw")}
          </Button>
        )}
        <ConfirmButton label={t("admin-pages-devices.revoke")} confirm={t("admin-pages-devices.revoke")} busy={busy} onConfirm={revoke} />
      </div>
    </div>
  );
}

function EnrollDialog({
  target,
  subjects,
  onClose,
  onSubjectCreated,
  onEnrolled,
}: {
  target: { device: Device; revision: number } | null;
  subjects: OwnerSubject[];
  onClose: () => void;
  onSubjectCreated: (s: OwnerSubject) => void;
  onEnrolled: (deviceId: string, binding: DeviceOwnerBinding) => void;
}) {
  const [selection, setSelection] = useState(NEW_SUBJECT_OPTION);
  const [label, setLabel] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!target) return;
    setSelection(subjects.length > 0 ? subjects[0].owner_subject : NEW_SUBJECT_OPTION);
    setLabel(t("admin-pages-devices.sharing_default_owner_label"));
    setError("");
    setBusy(false);
    // Re-initialize only when opening for a new device target; keep a freshly created subject selected across retries.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target?.device.id]);

  const creating = subjects.length === 0 || selection === NEW_SUBJECT_OPTION;
  const trimmedLabel = label.trim();
  const canSubmit = Boolean(target) && !busy && (!creating || trimmedLabel.length > 0);

  const submit = async () => {
    if (!target || !canSubmit) return;
    setBusy(true);
    setError("");
    try {
      let subjectId = selection;
      if (creating) {
        const created = await createOwnerSubject(trimmedLabel, CREATE_OWNER_REASON);
        onSubjectCreated(created);
        subjectId = created.owner_subject;
        setSelection(created.owner_subject);
      }
      const binding = await enrollDeviceOwner(target.device.id, subjectId, target.revision, ENROLL_DEVICE_REASON);
      toast(t("admin-pages-devices.sharing_enrolled_toast", { name: target.device.name }), "ok");
      onEnrolled(target.device.id, binding);
    } catch (e) {
      const msg = errorText(e);
      setError(msg);
      toast(msg, "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={Boolean(target)}
      onClose={() => !busy && onClose()}
      title={target ? t("admin-pages-devices.sharing_enroll_title", { name: target.device.name }) : ""}
      width={460}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("admin-parts.cancel")}
          </Button>
          <Button tone="primary" busy={busy} disabled={!canSubmit} onClick={() => void submit()}>
            {t("admin-pages-devices.sharing_allow")}
          </Button>
        </>
      }
    >
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <p className="text-meta leading-relaxed text-ink-2">
          {subjects.length === 0
            ? t("admin-pages-devices.sharing_enroll_create_intro")
            : t("admin-pages-devices.sharing_enroll_select_intro")}
        </p>
        {subjects.length > 0 && (
          <fieldset className="space-y-1.5">
            <legend className="mb-1 text-label font-medium text-ink-2">{t("admin-pages-devices.sharing_owner_choose_legend")}</legend>
            <div className="divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
              {subjects.map((s) => (
                <label key={s.owner_subject} className="flex cursor-pointer items-center gap-2.5 px-3 py-2 text-meta text-ink">
                  <input
                    type="radio"
                    name="owner-subject"
                    value={s.owner_subject}
                    checked={selection === s.owner_subject}
                    disabled={busy}
                    onChange={() => setSelection(s.owner_subject)}
                  />
                  <span className="min-w-0 flex-1">{s.label}</span>
                </label>
              ))}
              <label className="flex cursor-pointer items-center gap-2.5 px-3 py-2 text-meta text-ink-2">
                <input
                  type="radio"
                  name="owner-subject"
                  value={NEW_SUBJECT_OPTION}
                  checked={selection === NEW_SUBJECT_OPTION}
                  disabled={busy}
                  onChange={() => setSelection(NEW_SUBJECT_OPTION)}
                />
                <span>{t("admin-pages-devices.sharing_create_new_option")}</span>
              </label>
            </div>
          </fieldset>
        )}
        {creating && (
          <Field
            label={t("admin-pages-devices.sharing_owner_label_field")}
            placeholder={t("admin-pages-devices.sharing_owner_label_placeholder")}
            hint={t("admin-pages-devices.sharing_owner_label_hint")}
            value={label}
            onChange={setLabel}
            maxLength={120}
            disabled={busy}
            autoFocus={subjects.length === 0}
          />
        )}
        <p className="text-submeta leading-relaxed text-ink-3">{t("admin-pages-devices.sharing_enroll_note")}</p>
        {error && <p className="text-label leading-relaxed text-red">{error}</p>}
      </form>
    </Dialog>
  );
}

function WithdrawDialog({
  target,
  onClose,
  onWithdrawn,
}: {
  target: { device: Device; revision: number } | null;
  onClose: () => void;
  onWithdrawn: (deviceId: string) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!target) return;
    setError("");
    setBusy(false);
  }, [target]);

  const confirm = async () => {
    if (!target || busy) return;
    setBusy(true);
    setError("");
    try {
      await withdrawDeviceOwner(target.device.id, target.revision, WITHDRAW_DEVICE_REASON);
      toast(t("admin-pages-devices.sharing_withdrawn_toast", { name: target.device.name }), "ok");
      onWithdrawn(target.device.id);
    } catch (e) {
      const msg = errorText(e);
      setError(msg);
      toast(msg, "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={Boolean(target)}
      onClose={() => !busy && onClose()}
      title={t("admin-pages-devices.sharing_withdraw_title")}
      width={460}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("admin-parts.cancel")}
          </Button>
          <Button tone="danger" busy={busy} onClick={() => void confirm()}>
            {t("admin-pages-devices.sharing_withdraw_confirm")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <p className="text-meta leading-relaxed text-ink-2">
          {target ? t("admin-pages-devices.sharing_withdraw_body", { name: target.device.name }) : ""}
        </p>
        {error && <p className="text-label leading-relaxed text-red">{error}</p>}
      </div>
    </Dialog>
  );
}

function PairPhone({ open, onClose }: { open: boolean; onClose: () => void }) {
  const [pair, setPair] = useState<PhonePair | null>(null);
  const [error, setError] = useState("");
  const [round, setRound] = useState(0);
  const now = useNow(1000, Boolean(pair));
  useEffect(() => {
    if (!open) return;
    let live = true;
    setPair(null);
    setError("");
    adminApi<PhonePair>("/devices/pair", "POST").then(
      (p) => live && setPair(p),
      (e) => live && setError(errorText(e)),
    );
    return () => {
      live = false;
    };
  }, [open, round]);
  const left = pair ? countdown(pair.expires_at, now) : "";
  return (
    <Dialog open={open} onClose={onClose} title={t("admin-pages-devices.pair_phone")} width={460}>
      {!pair && !error && <div className="py-10 text-center text-[12.5px] text-ink-3">{t("admin-pages-devices.generating")}</div>}
      {error && <p className="py-3 text-[12.5px] text-red">{error}</p>}
      {pair && (
        <div className="flex flex-col items-center">
          <div className="relative">
            <Qr rows={pair.qr.rows} label={t("admin-pages-devices.qr_label")} size={208} />
            {!left && (
              <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 rounded-[10px] bg-surface/90 backdrop-blur-[2px]">
                <span className="text-[12.5px] text-ink-2">{t("admin-pages-devices.qr_expired")}</span>
                <Button icon="retry" onClick={() => setRound((r) => r + 1)}>
                  {t("admin-pages-devices.regenerate")}
                </Button>
              </div>
            )}
          </div>
          <p className="mt-3 text-center text-[12.5px] leading-relaxed text-ink-2">
            {left ? tRich("admin-pages-devices.scan_left", { left: <span className="font-mono text-ink">{left}</span> }) : t("admin-pages-devices.scan_expired")}
          </p>
          <div className="mt-4 w-full divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
            <div className="flex items-center gap-3 px-3 py-2">
              <span className="min-w-14 shrink-0 whitespace-nowrap text-[11.5px] text-ink-3">{t("admin-pages-devices.address")}</span>
              <CopyValue value={pair.url} className="min-w-0 flex-1" />
            </div>
            {pair.fp && (
              <div className="flex items-center gap-3 px-3 py-2">
                <span className="min-w-14 shrink-0 whitespace-nowrap text-[11.5px] text-ink-3">{t("admin-pages-devices.fingerprint")}</span>
                <CopyValue value={pair.fp} className="min-w-0 flex-1" />
              </div>
            )}
            <div className="flex items-center gap-3 px-3 py-2">
              <span className="min-w-14 shrink-0 whitespace-nowrap text-[11.5px] text-ink-3">{t("admin-pages-devices.link")}</span>
              <CopyValue value={pair.pair_url} label={t("admin-pages-devices.copy_pair_link")} className="min-w-0 flex-1" />
            </div>
          </div>
          <p className="mt-3 text-center text-[11.5px] leading-relaxed text-ink-3">{t("admin-pages-devices.qr_warning")}</p>
        </div>
      )}
    </Dialog>
  );
}
