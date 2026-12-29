# Home Assistant

Your own Home Assistant in Persona: areas and devices on the main navigation (with an optional 3D cutaway RoomPlan view and live UI v6 camera snapshots capped within the hub's 4 MB `ui.image` limit), one-tap shortcuts saved as Home Assistant scripts, search, controls and history; assistant tools for the logbook, long-term statistics and energy, automations and scripts, calls by area that skip devices' settings, speaking on a speaker and camera snapshots, whose writes the phone confirms; and watch rules that notify the phone or wake the assistant when something happens at home.

## Open a live camera feed

In **Camera live stream links** (`camera_stream_links`), enter one exact
camera entity ID and its HTTPS viewer URL per line, up to 50 entries.

```text
camera.porch https://cameras.example.com/porch
```

**Watch live** opens the viewer from the camera's snapshot on its detail
page (UI v6 or later). Only visible, available cameras with a matching
entry get a link. Leave the setting empty to keep snapshots alone.

The extension never fetches the URL. Anyone who can see the link can
read the full address, so use a viewer that handles sign-in and omit
tokens and credentials. Native links require HTTPS. Invalid entries and
URLs over 2,048 bytes are skipped. The last valid entry for a camera wins.

## Review time inside a sensor range

Ask Assistant “Over the last 24 hours, how long did this sensor stay
above my chosen limit, and was the fan on at the same time?” Find the
exact visible IDs and the sensor's current unit first. Use
`homeassistant_sensor_range` with limits you specify. The values below
illustrate the request format.

```json
{
  "sensor_id": "sensor.indoor",
  "unit": "°C",
  "lower": 20,
  "upper": 24,
  "appliance_id": "fan.study",
  "hours": 24,
  "language": "en"
}
```

- Provide one or both bounds. A reading equal to a bound is inside.
  Use the exact reported unit. No conversion is performed. This tool
  does not choose a suitable range for the home or its occupants.
- The default is 24 elapsed hours. Choose 1–168 hours, or replace `hours`
  with `start` and `end` using full timestamps with UTC offsets and
  whole seconds. The end is exclusive. The interval must be in the past
  and no longer than 168 hours.
- Only a particular `fan.*` or `switch.*` is supported as the optional
  appliance. A wildcard, service or control command is never accepted.
  When hidden areas are configured, both targets must have a verified
  visible area. An unavailable area map prevents the history query.

### Understand the result

`total` and `dates` count seconds below, within and above the range. Dates
use the Persona server's configured time zone. Durations use real elapsed
time across midnight, repeated hours and skipped times. A reading lasts
until the next recorded update. Set `max_hold_minutes` from 1 to 10,080 to
limit this assumption. Later time counts as unknown until a new reading.

The mean weights each numeric reading by the time it covered. A value of 10
lasting 50 minutes followed by 40 for 10 minutes has a mean of 15. Unknown
periods are excluded. Minimum, maximum and mean are `null` when no interval
can be measured. `missing_coverage` distinguishes time before the first
reading, unavailable states, invalid numbers, unit changes and expired
holds. Current values never fill gaps in history.

`longest_above` and `longest_below` show continuous excursions, including
their extreme reading. Equal durations favor the earlier span. Boundaries
touching the requested start or end may be part of a longer excursion.
A clock change, a new reading still on the same side or an appliance
transition does not split one.

With an appliance, each sensor band also shows seconds reported on, off
and unknown. `no_reading` covers the appliance when the sensor has no
usable reading. Check `partial_coverage` before interpreting the result.
Overlap alone cannot determine a cause or energy consumption.

The tool uses the [Home Assistant history endpoint](https://contributors.home-assistant.io/core/internals/rest-api/)
with only the selected IDs, all reported changes and historical units.
It accepts up to 12,000 records and 3 MiB in one history response.
Use a shorter interval if necessary. No entity names, IDs, attributes,
raw event list or credentials appear in the report. No state changes,
automations or new storage are involved.

## Localization

- Navigation entry and settings labels ship in Simplified Chinese, English, and Japanese (`l10n/en.json`, `l10n/ja.json`).
- Page UI text (overview, rooms, entity details, activity, automations, search, shortcut forms, dialogs, toasts, and 3D scene descriptions/pin states) follows `r.Locale` in Simplified Chinese and English (falling back to English for other locales, and keeping Simplified Chinese when `Locale` is empty).
- User-defined Home Assistant entity, area, scene, and shortcut names stay verbatim. The sensor report accepts `en`, `zh-Hans` and `ja` for its notes.

## References

- [Manifest](persona-extension.json)
- [Extensions guide](../README.md)
