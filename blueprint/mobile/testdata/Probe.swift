import Foundation

// Memory fixture. Use a protected device vault in a distributed app.
private final class TestVault: ForestVault, @unchecked Sendable {
    private let lock=NSLock()
    private var data: Data?
    func read() throws -> Data? { lock.lock();defer { lock.unlock() }; return data }
    func write(_ value:Data?) throws { lock.lock();defer { lock.unlock() }; data=value }
}
@main enum Probe {
    static func check(_ value:Bool, line:Int=#line) throws {
        if !value { fatalError("SDK contract failed at line \(line)") }
    }
    static func main() async throws {
        let url=ProcessInfo.processInfo.environment["FOREST_TEST_APP"]!
        let vault=TestVault()
        let client=try ForestClient(baseURL:url,vault:vault)
        func mail() async throws -> String {
            let (data,_)=try await URLSession.shared.data(from:URL(string:url+"/fixture/mail")!)
            return String(decoding:data,as:UTF8.self)
        }
        try await client.signUp(email:"alice@example.com",password:"temporary-password")
        try await client.verifyEmail(token:mail())
        try await client.forgotPassword(email:"alice@example.com")
        try await client.resetPassword(token:mail(),password:"replacement-password")
        _=try await client.signIn(email:"alice@example.com",password:"replacement-password")
        try await client.refresh()
        try await client.registerPush("dev-token")
        _=try await client.poll()
        let user=try await client.customers.create(CustomerPatch(name:"Alice",email:"alice@example.com"))
        let id=String(user.id)
        _=try await client.customers.create(CustomerPatch(name:"Bob",email:"bob@example.com"))
        let order=try await client.orders.create(OrderPatch(customerId:user.id,status:"paid",total:"2.75"))
        let page=try await client.customers.list(limit:1,cursor:"")
        try check(page.hasMore && page.nextCursor != nil)
        let next=try await client.customers.list(limit:1,cursor:page.nextCursor)
        try check(page.items[0].id != next.items[0].id)
        try check(try await client.customers.list(filter:CustomerFilter(name:"Alice")).items.count==1)
        try check(try await client.customers.relatedOrders(id).items.first?.total=="2.75")
        try check(try await client.orders.relatedCustomer(String(order.id))?.name=="Alice")
        try check(try await client.poll().count>0)
        _=try await client.poll(channels:["books"])
        _=try await client.poll(channels:["books"],subscription:"detail")
        _=try await client.poll(channels:["chat"])
        try await client.publish("books",data:.string("one"))
        try await client.publish("chat",data:.string("two"))
        try check(try await client.poll(channels:["chat"]).first?["data"]["payload"].text=="two")
        try check(try await client.poll(channels:["books"]).first?["data"]["payload"].text=="one")
        try check(try await client.poll(channels:["books"],subscription:"detail").first?["data"]["payload"].text=="one")
        try check(try await client.poll(channels:["books"]).isEmpty)
        let start=Date()
        for _ in 0..<25 { _=try await client.customers.get(id) }
        print("25 uncached reads: \(-start.timeIntervalSinceNow*1000) ms")
        _=try await client.customers.get(id,maxAge:60)
        try await client.lifecycle(online:false,active:false)
        try check(try await client.customers.get(id)?.name=="Alice")
        try await client.customers.enqueueUpdate(id,CustomerPatch(name:"Updated"),key:"request-1")
        let restored=try ForestClient(baseURL:url,vault:vault)
        try await restored.restore()
        try check(await restored.pending==1)
        try await restored.lifecycle(online:true,active:true)
        try check(try await restored.customers.get(id)?.name=="Updated")
        try await restored.customers.enqueueUpdate(id,CustomerPatch(name:"Conflict"),key:"request-1")
        do {
            try await restored.sync()
            throw ForestFailure.invalidResponse
        } catch ForestFailure.http(422) {}
        try check(await restored.firstPendingKey=="request-1")
        try await restored.discard("request-1")
        try check(await restored.pending==0)
        let file=Data("hello".utf8)
        let upload=try await restored.startUpload("private","a/b.txt",size:file.count,contentType:"text/plain")
        _=try await restored.resumeUpload(upload,data:file)
        try check(try await restored.download("private","a/b.txt")==file)
        _=try await restored.signedURL("private","a/b.txt")
        try await restored.removeFile("private","a/b.txt")
        try await restored.orders.delete(String(order.id))
        try check(try await restored.orders.get(String(order.id))==nil)
        try await restored.customers.enqueueCreate(CustomerPatch(name:"Once",email:"once@example.com"),key:"lost-response")
        do { try await restored.sync(); throw ForestFailure.invalidResponse } catch ForestFailure.http(503) {}
        let app=try ForestClient(baseURL:url,vault:vault)
        try await app.restore()
        try check(await app.firstPendingKey=="lost-response")
        try await app.sync()
        try check(try await app.customers.list(filter:CustomerFilter(name:"Once")).items.count==1)

        func fixture(_ name:String) async throws {
            _=try await URLSession.shared.data(from:URL(string:url+"/fixture/"+name)!)
        }
        _=try await app.customers.get(id,maxAge:60)
        try await app.customers.enqueueUpdate(id,CustomerPatch(name:"Reviewed"),key:"held-action")
        try await fixture("outage")
        do { try await app.refresh(); throw ForestFailure.invalidResponse } catch ForestFailure.http(503) {}
        try check(await app.user != nil)
        try check(await app.firstPendingKey=="held-action")
        try await fixture("expire")
        try await app.refresh()
        try await fixture("demote")
        do { try await app.sync(); throw ForestFailure.invalidResponse } catch ForestFailure.sessionChanged {}
        try check(await app.pending==1)
        try check(await app.reviewRequired)
        try check(await app.firstPendingKey==nil)
        try check(await app.heldKeys.isEmpty)
        do { try await app.resumePending("held-action"); throw ForestFailure.invalidResponse } catch ForestFailure.queueConflict {}
        try await app.lifecycle(online:false,active:true)
        do { _=try await app.customers.get(id); throw ForestFailure.invalidResponse } catch ForestFailure.offline {}
        try await app.lifecycle(online:true,active:true)
        try await fixture("restore")
        try await app.refresh()
        try await app.sync()
        try check(try await app.customers.get(id,maxAge:60)?.name=="Updated")
        try await fixture("reject")
        do { try await app.refresh(); throw ForestFailure.invalidResponse } catch ForestFailure.http(401) {}
        try check(await app.user==nil)
        let retry=try ForestClient(baseURL:url,vault:vault)
        try await retry.restore()
        try check(await retry.user==nil)
        try await retry.lifecycle(online:false,active:true)
        do { _=try await retry.customers.get(id); throw ForestFailure.invalidResponse } catch ForestFailure.offline {}
        try await retry.lifecycle(online:true,active:true)
        for other in ["bob@example.com","other-shop@example.com"] {
            _=try await retry.signIn(email:other,password:"fixture")
            try check(await retry.pending==0)
            try check(await retry.firstPendingKey==nil)
            do { try await retry.discardHeld(); throw ForestFailure.invalidResponse } catch ForestFailure.queueConflict {}
            try await retry.sync()
            try await retry.signOut()
        }
        _=try await retry.signIn(email:"alice@example.com",password:"fixture")
        try check(await retry.reviewRequired)
        try check(await retry.heldKeys==["held-action"])
        try await retry.sync()
        try check(await retry.firstPendingKey=="held-action")
        try await retry.resumePending("held-action")
        try await retry.sync()
        try check(try await retry.customers.get(id)?.name=="Reviewed")
        try await retry.customers.enqueueUpdate(id,CustomerPatch(name:"Discard"),key:"discard-me")
        try await fixture("reject")
        do { try await retry.refresh(); throw ForestFailure.invalidResponse } catch ForestFailure.http(401) {}
        _=try await retry.signIn(email:"alice@example.com",password:"fixture")
        try await retry.discardHeld()
        try check(await retry.pending==0)
        try await retry.signOut()
        try check(try vault.read()==nil)
    }
}
