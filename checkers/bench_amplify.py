"""Upload-amplification replay (stub: the controls come first)."""

NOT_DEFINED = 'not defined'
NOT_REPORTED = 'not reported'
UNKNOWN = 'UNKNOWN'
COV_OPENS_AT_TRACE = 'opens at the trace start'
COV_BEFORE_TRACE = 'before the trace'
COV_AFTER_TRACE_END = 'ends after the last trace event'
DEFAULT_CHUNK_SIZES = ()


def parse_size(text):
    raise NotImplementedError


def merge_ranges(ranges):
    raise NotImplementedError


def parse_trace(lines, device=None):
    raise NotImplementedError


def read_checkpoints(lines, verb='snapshot', volume=None):
    raise NotImplementedError


def align_from_wall(lines, wall_ns):
    raise NotImplementedError


def replay(trace, checkpoints, chunk_sizes, trace_start_mono_ns=None, boundary='invoke', measured_chunk_size=None):
    raise NotImplementedError


def render_markdown(report):
    raise NotImplementedError
