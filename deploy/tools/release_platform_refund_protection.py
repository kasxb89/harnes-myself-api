"""Pure, opt-in full-row protection for the independent media refund fence.

No runtime, SQL or mutation is executed by this source renderer. The existing
auth, task, funding and historical refund projections remain complete.
"""

POLICY = 'full_platform_refund_v1'


def once(text, before, after):
    if text.count(before) != 1:
        raise ValueError('platform_refund_protection_fragment_changed:' + before[:60])
    return text.replace(before, after, 1)


def selected(config):
    value = config.get('platform_refund_protection_policy')
    if value not in (None, POLICY):
        raise ValueError('unknown_platform_refund_protection_policy')
    return value


WRAPPERS = '''

_original_validate_protection = validate_protection
_original_compare_protection = compare_protection


def validate_protection(snapshot, require_uid277=True):
    _original_validate_protection(snapshot, require_uid277)
    rows=snapshot.get('platform_refunds')
    need(type(rows) is list,'complete_platform_refund_projection_required')
    previous=0
    for row in rows:
        need(type(row) is dict and set(row)=={'id','sha256'}
             and type(row['id']) is int and row['id']>previous
             and type(row['sha256']) is str and len(row['sha256'])==64
             and all(c in '0123456789abcdef' for c in row['sha256']),
             'unique_ordered_full_platform_refund_rows_required')
        previous=row['id']


def compare_protection(cold, warm, require_uid277=True):
    validate_protection(cold, require_uid277)
    validate_protection(warm, require_uid277)
    result=_original_compare_protection(cold,warm,require_uid277)
    need(cold['platform_refunds']==warm['platform_refunds'],
         'platform_refund_financial_resolution_changed_during_cutover')
    result['platform_refund_full_rows_preserved']=len(cold['platform_refunds'])
    return result
'''


TASK_PROJECTION = '''

def _task_projection_sql(original):
    task_begin="'tasks',coalesce((SELECT json_agg(x) FROM ("
    task_end=") x),'[]'::json),'h3_admissions'"
    prefix="""WITH parsed_tasks AS MATERIALIZED (
      SELECT id,user_id,coalesce(private_data::jsonb,'{}'::jsonb) AS private_json FROM tasks
    ), task_funding_refs AS MATERIALIZED (
      SELECT DISTINCT user_id,coalesce(private_json->>'funding_request_id','') AS request_id FROM parsed_tasks
    ), selected_funding_ids AS MATERIALIZED ("""
    need(original.startswith(prefix) and original.count(task_begin)==original.count(task_end)==1,
         'complete_original_task_projection_required')
    begin=original.index(task_begin)+len(task_begin);end=original.index(task_end,begin)
    dto=original[begin:end]
    source='FROM tasks t JOIN parsed_tasks p ON p.id=t.id CROSS JOIN LATERAL '
    replacement="FROM tasks t CROSS JOIN LATERAL (SELECT coalesce(t.private_data::jsonb,'{}'::jsonb) AS private_json OFFSET 0) p CROSS JOIN LATERAL "
    need(dto.startswith('SELECT t.id,t.task_id,t.user_id,t.channel_id,t.quota,t.status,')
         and dto.endswith(' stable_record ORDER BY t.id') and dto.count(source)==1
         and dto.count(' AS funding_request_id,')==1 and 'to_jsonb(stable_record)' in dto,
         'complete_original_task_DTO_required')
    # Preserve every original DTO expression and schema-derived stable field.
    # OFFSET 0 prevents flattening the one private JSON parse per original row.
    projected=_replace_once(dto,source,replacement)
    new_prefix='WITH task_projection AS MATERIALIZED (\\n      '+projected+"\\n    ), task_funding_refs AS MATERIALIZED (\\n      SELECT DISTINCT user_id,funding_request_id AS request_id FROM task_projection\\n    ), selected_funding_ids AS MATERIALIZED ("
    result=_replace_once(original,prefix,new_prefix)
    return _replace_once(result,task_begin+dto+task_end,
                         task_begin+'SELECT * FROM task_projection ORDER BY id'+task_end)
'''


def render(text):
    # selected_funding_ids is a UNION of primary keys: its rows are unique
    # and non-null. ANY therefore preserves each original join's 0/1 row
    # multiplicity, while allowing the existing keyed indexes with hash-only
    # planner settings. The selected set and every projection stay unchanged.
    text=once(text,'SELECT f.* FROM wallet_funding_requests f JOIN selected_funding_ids s ON s.id=f.id',
              'SELECT f.* FROM wallet_funding_requests f WHERE f.id = ANY(ARRAY(SELECT id FROM selected_funding_ids))')
    text=once(text,'SELECT e.* FROM wallet_funding_events e JOIN selected_funding_ids f ON f.id=e.funding_request_id',
              'SELECT e.* FROM wallet_funding_events e WHERE e.funding_request_id = ANY(ARRAY(SELECT id FROM selected_funding_ids))')
    text=once(text,'SELECT a.* FROM wallet_funding_allocations a JOIN selected_funding_ids f ON f.id=a.funding_request_id',
              'SELECT a.* FROM wallet_funding_allocations a WHERE a.funding_request_id = ANY(ARRAY(SELECT id FROM selected_funding_ids))')
    # DISTINCT (user_id,request_id) gives the original JOIN zero/one matches per
    # funding row. EXISTS retains both comparisons, empty keys and the UNION.
    text=once(text,'SELECT f.id FROM wallet_funding_requests f JOIN task_funding_refs r ON r.user_id=f.user_id AND r.request_id=f.request_id',
              'SELECT f.id FROM wallet_funding_requests f WHERE EXISTS (SELECT 1 FROM task_funding_refs r WHERE r.user_id=f.user_id AND r.request_id=f.request_id)')
    text=once(text,'    return _replace_once(sql, old_ctes, new_ctes)\n',
              '    return _task_projection_sql(_replace_once(sql, old_ctes, new_ctes))\n')
    text=once(text,"len(relations) == 2, 'two_schema_relations_required'",
              "len(relations) == 3, 'three_schema_relations_required'")
    text=once(text,"name in ('tasks', 'wallet_funding_requests')",
              "name in ('tasks', 'wallet_funding_requests', 'media_platform_refunds')")
    text=once(text,"WHERE c.oid IN ('public.tasks'::regclass,'public.wallet_funding_requests'::regclass)",
              "WHERE c.oid IN ('public.tasks'::regclass,'public.wallet_funding_requests'::regclass,'public.media_platform_refunds'::regclass)")
    text=once(text,"        result[name] = relation\n",
              "        if name == 'wallet_funding_requests':\n"
              "            need('platform_refund_receipt_id' in names,'permanent_funding_closure_column_required')\n"
              "        result[name] = relation\n")
    text=once(text,"    return _optimized_sql(projection)\n",
              "    sql=_optimized_sql(projection)\n"
              "    need(sql.endswith(')'), 'complete_ledger_expression_required')\n"
              "    return sql[:-1]+\",'platform_refunds',coalesce((SELECT json_agg(x) FROM (SELECT p.id,encode(sha256(convert_to(to_jsonb(p)::text,'UTF8')),'hex') AS sha256 FROM public.media_platform_refunds p ORDER BY p.id) x),'[]'::json))\"\n")
    text=once(text,'LOCK TABLE public.tasks,public.wallet_funding_requests IN ACCESS SHARE MODE;',
              'LOCK TABLE public.tasks,public.wallet_funding_requests,public.media_platform_refunds IN ACCESS SHARE MODE;')
    text=once(text,"    to_regclass('wallet_funding_requests') IS DISTINCT FROM to_regclass('public.wallet_funding_requests')\n",
              "    to_regclass('wallet_funding_requests') IS DISTINCT FROM to_regclass('public.wallet_funding_requests') OR\n"
              "    to_regclass('media_platform_refunds') IS DISTINCT FROM to_regclass('public.media_platform_refunds')\n")
    # Keep the original DO/schema/bound assertions and the exact JSON value.
    # The normal PG adapter returns buffered output only after ON_ERROR_STOP,
    # FETCH, CLOSE and COMMIT exit zero. The cursor cannot survive this TX.
    text=once(text,'DECLARE schema_before jsonb; schema_after jsonb; ledger json;',
              "DECLARE schema_before jsonb; schema_after jsonb; ledger json;\n        capture_cursor refcursor := 'release_complete_capture';")
    text=once(text,"PERFORM set_config('harnes.task_capture_envelope',json_build_object(\n   'schema_before',schema_before,'ledger',ledger,'schema_after',schema_after)::text,true);",
              "OPEN capture_cursor NO SCROLL FOR SELECT json_build_object(\n   'schema_before',schema_before,'ledger',ledger,'schema_after',schema_after);")
    text=once(text,"SELECT current_setting('harnes.task_capture_envelope')::json",
              'FETCH ALL FROM release_complete_capture;\nCLOSE release_complete_capture')
    return text+TASK_PROJECTION+WRAPPERS


def render_synthetic_seed(text):
    """Prepare ONLY the fresh qualification DB before its first fake user.

    The normal old master has created its original schema and the seeder's
    existing exact scope/DSN checks and all-empty row checks still apply.
    This is not an application startup or production migration entry point.
    """
    before='''		need(n == 0, "database is not fresh for one-shot seed")
	}
'''
    after=before+'''	// New qualification scope only: old63 cannot create this additive
	// schema. Prepare it before any synthetic funding or cold capture.
	need(!model.DB.Migrator().HasColumn(&model.WalletFundingRequest{}, "PlatformRefundReceiptID"), "synthetic closing column already exists")
	need(!model.DB.Migrator().HasTable(&model.MediaPlatformRefund{}), "synthetic platform refund table already exists")
	need(model.DB.Migrator().AddColumn(&model.WalletFundingRequest{}, "PlatformRefundReceiptID") == nil, "synthetic additive closing column failed")
	need(model.DB.AutoMigrate(&model.MediaPlatformRefund{}) == nil, "synthetic independent refund schema failed")
'''
    return once(text,before,after)
