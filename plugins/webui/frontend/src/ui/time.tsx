import {fullTime, formatTime, type TimeOptions} from "../time-format";

/** A visible time in the one format, with the full date and time as its `title` and a machine-readable `dateTime`. */
export function Time({value, className, ...options}: {value: string | number | Date; className?: string} & TimeOptions) {
  const at = value instanceof Date ? value : new Date(value);
  const valid = !Number.isNaN(at.valueOf());
  return <time className={className} dateTime={valid ? at.toISOString() : undefined} title={fullTime(value, options)}>{formatTime(value, options)}</time>;
}
