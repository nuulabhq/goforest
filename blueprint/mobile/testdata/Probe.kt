package forest

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import kotlin.test.Test
import kotlin.time.measureTime

class Probe {
    @Test fun live() = runBlocking {
        val url = System.getenv("FOREST_TEST_APP")
        val key=javax.crypto.KeyGenerator.getInstance("AES").apply{ init(256) }.generateKey()
        val path=java.nio.file.Path.of(".forest-fixture")
        val vault=ForestJvmVault(path){ key }
        val client = ForestClient(url,vault=vault)
        fun mail() = java.net.URI.create("$url/fixture/mail").toURL().readText()
        client.signUp("alice@example.com","temporary-password")
        client.verifyEmail(mail())
        client.forgotPassword("alice@example.com")
        client.resetPassword(mail(),"replacement-password")
        client.signIn("alice@example.com","replacement-password")
        client.refresh()
        client.registerPush("local")
        client.poll()
        val user=client.customers.create(CustomerPatch(name="Alice",email="a@example.com"))
        val id=user.id.toString()
        client.customers.create(CustomerPatch(name="Bob",email="b@example.com"))
        val order=client.orders.create(OrderPatch(customerId=user.id,total="2.75",status="paid"))
        val page=client.customers.list(limit=1,cursor="")
        check(page.hasMore && page.nextCursor!=null)
        val next=client.customers.list(limit=1,cursor=page.nextCursor)
        check(page.items.first().id!=next.items.first().id)
        check(client.customers.list(filter=CustomerFilter(name="Alice")).items.size==1)
        check(client.customers.relatedOrders(id).items.first().total=="2.75")
        check(client.orders.relatedCustomer(order.id.toString())?.name=="Alice")
        check(client.poll().isNotEmpty())
        client.poll(listOf("books"))
        client.poll(listOf("books"), subscription="detail")
        client.poll(listOf("chat"))
        client.publish("books",JsonPrimitive("one"))
        client.publish("chat",JsonPrimitive("two"))
        check(client.poll(listOf("chat")).first()["data"]?.jsonObject?.get("payload")==JsonPrimitive("two"))
        check(client.poll(listOf("books")).first()["data"]?.jsonObject?.get("payload")==JsonPrimitive("one"))
        check(client.poll(listOf("books"),subscription="detail").first()["data"]?.jsonObject?.get("payload")==JsonPrimitive("one"))
        check(client.poll(listOf("books")).isEmpty())
        val elapsed=measureTime { repeat(25) { client.customers.get(id) } }
        println("25 uncached reads: $elapsed")
        client.customers.get(id,maxAgeMillis=60000)
        client.lifecycle(online=false,active=false)
        check(client.customers.get(id)?.name=="Alice")
        client.customers.enqueueUpdate(id,CustomerPatch(name="Updated"),key="request-1")
        client.close()
        val restored=ForestClient(url,vault=vault)
        restored.restore()
        check(restored.pending()==1)
        restored.lifecycle(online=true,active=true)
        check(restored.customers.get(id)?.name=="Updated")
        restored.customers.enqueueUpdate(id,CustomerPatch(name="Conflict"),key="request-1")
        try {
            restored.sync()
            error("Expected key conflict")
        } catch (e:ForestFailure) {
            check(e.status==422)
        }
        check(restored.firstPendingKey()=="request-1")
        restored.discard("request-1")
        check(restored.pending()==0)
        val file="hello".encodeToByteArray()
        val upload=restored.startUpload("private","a/b.txt",file.size,"text/plain")
        restored.resumeUpload(upload,file)
        check(restored.download("private","a/b.txt").contentEquals(file))
        restored.signedURL("private","a/b.txt")
        restored.removeFile("private","a/b.txt")
        restored.orders.delete(order.id.toString())
        check(restored.orders.get(order.id.toString())==null)
        restored.customers.enqueueCreate(CustomerPatch(name="Once",email="once@example.com"),key="lost-response")
        try { restored.sync(); error("Expected interrupted response") } catch(e:ForestFailure) { check(e.status==503) }
        restored.close()
        val app=ForestClient(url,vault=vault)
        app.restore()
        check(app.firstPendingKey()=="lost-response")
        app.sync()
        check(app.customers.list(filter=CustomerFilter(name="Once")).items.size==1)

        fun fixture(name:String) = java.net.URI.create("$url/fixture/$name").toURL().readText()
        app.customers.get(id,maxAgeMillis=60000)
        app.customers.enqueueUpdate(id,CustomerPatch(name="Reviewed"),key="held-action")
        fixture("outage")
        try { app.refresh(); error("Expected outage") } catch(e:ForestFailure) { check(e.status==503) }
        check(app.user()!=null && app.firstPendingKey()=="held-action")
        fixture("expire")
        app.refresh()
        fixture("demote")
        try { app.sync(); error("Expected role change") } catch(e:ForestFailure) { check(e.status==409) }
        check(app.reviewRequired() && app.pending()==1 && app.firstPendingKey()==null)
        check(app.heldKeys().isEmpty())
        try { app.resumePending("held-action"); error("Replay after role change") } catch (_:IllegalArgumentException) {}
        app.lifecycle(online=false,active=true)
        try { app.customers.get(id); error("Stale role cache") } catch(e:ForestFailure) { check(e.status==0) }
        app.lifecycle(online=true,active=true)
        fixture("restore")
        app.refresh()
        app.sync()
        check(app.customers.get(id,maxAgeMillis=60000)?.name=="Updated")
        fixture("reject")
        try { app.refresh(); error("Expected rejection") } catch(e:ForestFailure) { check(e.status==401) }
        check(app.user()==null)
        app.close()
        val retry=ForestClient(url,vault=vault)
        retry.restore()
        check(retry.user()==null)
        retry.lifecycle(online=false,active=true)
        try { retry.customers.get(id); error("Stale session cache") } catch(e:ForestFailure) { check(e.status==0) }
        retry.lifecycle(online=true,active=true)
        for(other in listOf("bob@example.com","other-shop@example.com")){
            retry.signIn(other,"fixture")
            check(retry.pending()==0 && retry.firstPendingKey()==null)
            try { retry.discardHeld(); error("Cross-account discard") } catch (_:IllegalArgumentException) {}
            retry.sync()
            retry.signOut()
        }
        retry.signIn("alice@example.com","fixture")
        check(retry.reviewRequired())
        check(retry.heldKeys()==listOf("held-action"))
        retry.sync()
        check(retry.firstPendingKey()=="held-action")
        retry.resumePending("held-action")
        retry.sync()
        check(retry.customers.get(id)?.name=="Reviewed")
        retry.customers.enqueueUpdate(id,CustomerPatch(name="Discard"),key="discard-me")
        fixture("reject")
        try { retry.refresh(); error("Expected rejection") } catch(e:ForestFailure) { check(e.status==401) }
        retry.signIn("alice@example.com","fixture")
        retry.discardHeld()
        check(retry.pending()==0)
        retry.signOut()
        check(!java.nio.file.Files.exists(path))
        retry.close()
    }
}
