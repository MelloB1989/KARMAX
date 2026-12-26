import json,http.server,os,glob
import sys; D=sys.argv[1]; os.makedirs(D+'/req',exist_ok=True)
class H(http.server.BaseHTTPRequestHandler):
    protocol_version='HTTP/1.1'
    def log_message(self,*a): pass
    def do_GET(self): self.out(404,b'{}')
    do_HEAD=do_GET
    def out(self,c,b,t='application/json'):
        self.send_response(c); self.send_header('content-type',t); self.send_header('content-length',str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_POST(self):
        n=int(self.headers.get('content-length') or 0); raw=self.rfile.read(n)
        try: q=json.loads(raw)
        except Exception: q={}
        if 'messages' not in self.path or 'count_tokens' in self.path: return self.out(404,b'{}')
        k=len(glob.glob(D+'/req/*')); auth=self.headers.get('authorization','')+self.headers.get('x-api-key','')
        json.dump({'auth_ok':'LOGIN-made-up' in auth,'q':q},open(D+'/req/%04d'%k,'w'))
        plan=json.load(open(D+'/plan'))
        if plan.get('error'): return self.out(plan['error'][0],json.dumps({'type':'error','error':{'type':'invalid_request_error','message':plan['error'][1]}}).encode())
        last=q['messages'][-1]['content']
        done=isinstance(last,list) and any(b.get('type')=='tool_result' for b in last)
        calls=plan.get('calls',[]) if q.get('tools') and not done else []
        blocks=[{'type':'tool_use','id':'toolu_%d_%d'%(k,i),'name':c[0],'input':c[1]} for i,c in enumerate(calls)] or [{'type':'text','text':plan.get('say','fine')}]
        ev=[('message_start',{'message':{'id':'m%d'%k,'type':'message','role':'assistant','model':q.get('model','m'),'content':[],'stop_reason':None,'stop_sequence':None,'usage':{'input_tokens':1,'output_tokens':1}}})]
        for i,b in enumerate(blocks):
            if b['type']=='text':
                ev+=[('content_block_start',{'index':i,'content_block':{'type':'text','text':''}}),('content_block_delta',{'index':i,'delta':{'type':'text_delta','text':b['text']}})]
            else:
                ev+=[('content_block_start',{'index':i,'content_block':dict(b,input={})}),('content_block_delta',{'index':i,'delta':{'type':'input_json_delta','partial_json':json.dumps(b['input'])}})]
            ev.append(('content_block_stop',{'index':i}))
        ev+=[('message_delta',{'delta':{'stop_reason':'tool_use' if calls else 'end_turn','stop_sequence':None},'usage':{'output_tokens':2}}),('message_stop',{})]
        self.out(200,''.join('event: %s\ndata: %s\n\n'%(e,json.dumps(dict(d,type=e))) for e,d in ev).encode(),'text/event-stream')
http.server.ThreadingHTTPServer(('127.0.0.1',int(sys.argv[2])),H).serve_forever()
